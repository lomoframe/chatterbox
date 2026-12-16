// Vulkan 捕获子集的 C 端 shim:pNext 链与 UAPI 结构体在这里拼装,
// Go 侧(internal/vk/vk.go)只做参数传递与生命周期管理。
#include "vk.h"

#include <errno.h>
#include <unistd.h>
#include <fcntl.h>
#include <stdarg.h>
#include <stdbool.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <vulkan/vulkan.h>

static void set_err(char *err, size_t errlen, const char *fmt, ...) {
	if (!err || errlen == 0) return;
	va_list ap;
	va_start(ap, fmt);
	vsnprintf(err, errlen, fmt, ap);
	va_end(ap);
}

/* 与 <drm/drm_fourcc.h> 的 DRM_FORMAT_* 一致(避免依赖该头文件)。 */
#define FOURCC(a, b, c, d) ((uint32_t)(a) | ((uint32_t)(b) << 8) | ((uint32_t)(c) << 16) | ((uint32_t)(d) << 24))

static VkFormat fourcc_to_vk(uint32_t f) {
	switch (f) {
	case FOURCC('X', 'R', '2', '4'): /* XRGB8888 */
	case FOURCC('A', 'R', '2', '4'): /* ARGB8888 */
		return VK_FORMAT_B8G8R8A8_UNORM;
	case FOURCC('X', 'B', '2', '4'): /* XBGR8888 */
	case FOURCC('A', 'B', '2', '4'): /* ABGR8888 */
		return VK_FORMAT_R8G8B8A8_UNORM;
	case FOURCC('X', 'R', '3', '0'): /* XRGB2101010 */
		return VK_FORMAT_A2R10G10B10_UNORM_PACK32;
	case FOURCC('X', 'B', '3', '0'): /* XBGR2101010 */
		return VK_FORMAT_A2B10G10R10_UNORM_PACK32;
	default:
		return VK_FORMAT_UNDEFINED;
	}
}

struct vk_ctx {
	VkInstance instance;
	VkPhysicalDevice phys;
	VkDevice dev;
	VkQueue queue;
	uint32_t queue_family;
	VkCommandPool cmd_pool;
	VkCommandBuffer cmd;
	VkFence fence;
	VkSampler sampler;
	VkDescriptorPool desc_pool;

	VkBuffer out_buf;
	VkDeviceMemory out_mem;
	uint8_t *out_map;
	size_t out_cap; /* 字节 */
	bool out_coherent;
};

struct vk_image {
	VkImage image;
	VkDeviceMemory mem;
	VkImageView view;
};

struct vk_pipe {
	VkShaderModule module;
	VkDescriptorSetLayout dsl;
	VkPipelineLayout layout;
	VkPipeline pipeline;
	VkDescriptorSet set;
	uint32_t push_size;
};

static bool has_ext(const VkExtensionProperties *props, uint32_t n, const char *name) {
	for (uint32_t i = 0; i < n; i++)
		if (strcmp(props[i].extensionName, name) == 0) return true;
	return false;
}

vk_ctx *vk_ctx_new(char *err, size_t errlen) {
	vk_ctx *c = calloc(1, sizeof(*c));
	if (!c) {
		set_err(err, errlen, "内存不足");
		return NULL;
	}

	VkApplicationInfo app = {
		.sType = VK_STRUCTURE_TYPE_APPLICATION_INFO,
		.pApplicationName = "chatterbox",
		.applicationVersion = VK_MAKE_VERSION(0, 1, 0),
		.pEngineName = "chatterbox",
		.apiVersion = VK_API_VERSION_1_1,
	};
	VkInstanceCreateInfo ici = {
		.sType = VK_STRUCTURE_TYPE_INSTANCE_CREATE_INFO,
		.pApplicationInfo = &app,
	};
	VkResult r = vkCreateInstance(&ici, NULL, &c->instance);
	if (r != VK_SUCCESS) {
		set_err(err, errlen, "vkCreateInstance: %d", r);
		goto fail;
	}

	uint32_t ndev = 0;
	vkEnumeratePhysicalDevices(c->instance, &ndev, NULL);
	if (ndev == 0) {
		set_err(err, errlen, "没有 Vulkan 物理设备");
		goto fail;
	}
	VkPhysicalDevice devs[16];
	if (ndev > 16) ndev = 16;
	vkEnumeratePhysicalDevices(c->instance, &ndev, devs);

	const char *want_ext[3] = {
		VK_KHR_EXTERNAL_MEMORY_FD_EXTENSION_NAME,
		VK_EXT_EXTERNAL_MEMORY_DMA_BUF_EXTENSION_NAME,
		VK_EXT_IMAGE_DRM_FORMAT_MODIFIER_EXTENSION_NAME,
	};
	bool found = false;
	for (uint32_t i = 0; i < ndev && !found; i++) {
		uint32_t ec = 0;
		vkEnumerateDeviceExtensionProperties(devs[i], NULL, &ec, NULL);
		VkExtensionProperties *eps = calloc(ec ? ec : 1, sizeof(*eps));
		if (!eps) continue;
		vkEnumerateDeviceExtensionProperties(devs[i], NULL, &ec, eps);
		bool ok = true;
		for (int w = 0; w < 3; w++)
			if (!has_ext(eps, ec, want_ext[w])) ok = false;
		free(eps);
		if (!ok) continue;

		uint32_t nfam = 0;
		vkGetPhysicalDeviceQueueFamilyProperties(devs[i], &nfam, NULL);
		VkQueueFamilyProperties *fams = calloc(nfam ? nfam : 1, sizeof(*fams));
		if (!fams) continue;
		vkGetPhysicalDeviceQueueFamilyProperties(devs[i], &nfam, fams);
		int fam = -1;
		for (uint32_t f = 0; f < nfam; f++)
			if (fams[f].queueFlags & VK_QUEUE_COMPUTE_BIT) {
				fam = (int)f;
				break;
			}
		free(fams);
		if (fam < 0) continue;
		c->phys = devs[i];
		c->queue_family = (uint32_t)fam;
		found = true;
	}
	if (!found) {
		set_err(err, errlen, "没有支持 compute + dma-buf 导入(VK_KHR_external_memory_fd / "
			"VK_EXT_external_memory_dma_buf / VK_EXT_image_drm_format_modifier)的 Vulkan 设备");
		goto fail;
	}

	float prio = 1.0f;
	VkDeviceQueueCreateInfo qci = {
		.sType = VK_STRUCTURE_TYPE_DEVICE_QUEUE_CREATE_INFO,
		.queueFamilyIndex = c->queue_family,
		.queueCount = 1,
		.pQueuePriorities = &prio,
	};
	VkDeviceCreateInfo dci = {
		.sType = VK_STRUCTURE_TYPE_DEVICE_CREATE_INFO,
		.queueCreateInfoCount = 1,
		.pQueueCreateInfos = &qci,
		.enabledExtensionCount = 3,
		.ppEnabledExtensionNames = want_ext,
	};
	r = vkCreateDevice(c->phys, &dci, NULL, &c->dev);
	if (r != VK_SUCCESS) {
		set_err(err, errlen, "vkCreateDevice: %d", r);
		goto fail;
	}
	vkGetDeviceQueue(c->dev, c->queue_family, 0, &c->queue);

	VkCommandPoolCreateInfo cpci = {
		.sType = VK_STRUCTURE_TYPE_COMMAND_POOL_CREATE_INFO,
		.flags = VK_COMMAND_POOL_CREATE_RESET_COMMAND_BUFFER_BIT,
		.queueFamilyIndex = c->queue_family,
	};
	if (vkCreateCommandPool(c->dev, &cpci, NULL, &c->cmd_pool) != VK_SUCCESS) {
		set_err(err, errlen, "vkCreateCommandPool 失败");
		goto fail;
	}
	VkCommandBufferAllocateInfo cbai = {
		.sType = VK_STRUCTURE_TYPE_COMMAND_BUFFER_ALLOCATE_INFO,
		.commandPool = c->cmd_pool,
		.level = VK_COMMAND_BUFFER_LEVEL_PRIMARY,
		.commandBufferCount = 1,
	};
	if (vkAllocateCommandBuffers(c->dev, &cbai, &c->cmd) != VK_SUCCESS) {
		set_err(err, errlen, "vkAllocateCommandBuffers 失败");
		goto fail;
	}
	VkFenceCreateInfo fci = {.sType = VK_STRUCTURE_TYPE_FENCE_CREATE_INFO};
	if (vkCreateFence(c->dev, &fci, NULL, &c->fence) != VK_SUCCESS) {
		set_err(err, errlen, "vkCreateFence 失败");
		goto fail;
	}

	VkSamplerCreateInfo sci = {
		.sType = VK_STRUCTURE_TYPE_SAMPLER_CREATE_INFO,
		.magFilter = VK_FILTER_NEAREST,
		.minFilter = VK_FILTER_NEAREST,
		.mipmapMode = VK_SAMPLER_MIPMAP_MODE_NEAREST,
		.addressModeU = VK_SAMPLER_ADDRESS_MODE_CLAMP_TO_EDGE,
		.addressModeV = VK_SAMPLER_ADDRESS_MODE_CLAMP_TO_EDGE,
		.addressModeW = VK_SAMPLER_ADDRESS_MODE_CLAMP_TO_EDGE,
		.maxLod = 0.0f,
	};
	if (vkCreateSampler(c->dev, &sci, NULL, &c->sampler) != VK_SUCCESS) {
		set_err(err, errlen, "vkCreateSampler 失败");
		goto fail;
	}

	VkDescriptorPoolSize sizes[2] = {
		{VK_DESCRIPTOR_TYPE_COMBINED_IMAGE_SAMPLER, 16},
		{VK_DESCRIPTOR_TYPE_STORAGE_BUFFER, 16},
	};
	VkDescriptorPoolCreateInfo dpci = {
		.sType = VK_STRUCTURE_TYPE_DESCRIPTOR_POOL_CREATE_INFO,
		.flags = VK_DESCRIPTOR_POOL_CREATE_FREE_DESCRIPTOR_SET_BIT,
		.maxSets = 16,
		.poolSizeCount = 2,
		.pPoolSizes = sizes,
	};
	if (vkCreateDescriptorPool(c->dev, &dpci, NULL, &c->desc_pool) != VK_SUCCESS) {
		set_err(err, errlen, "vkCreateDescriptorPool 失败");
		goto fail;
	}
	return c;

fail:
	vk_ctx_free(c);
	return NULL;
}

void vk_ctx_free(vk_ctx *c) {
	if (!c) return;
	if (c->dev) {
		vkDeviceWaitIdle(c->dev);
		if (c->out_buf) vkDestroyBuffer(c->dev, c->out_buf, NULL);
		if (c->out_mem) vkFreeMemory(c->dev, c->out_mem, NULL);
		if (c->sampler) vkDestroySampler(c->dev, c->sampler, NULL);
		if (c->desc_pool) vkDestroyDescriptorPool(c->dev, c->desc_pool, NULL);
		if (c->fence) vkDestroyFence(c->dev, c->fence, NULL);
		if (c->cmd_pool) vkDestroyCommandPool(c->dev, c->cmd_pool, NULL);
		vkDestroyDevice(c->dev, NULL);
	}
	if (c->instance) vkDestroyInstance(c->instance, NULL);
	free(c);
}

vk_image *vk_import(vk_ctx *c, int fd, uint32_t width, uint32_t height,
                    uint32_t fourcc, uint64_t modifier, uint32_t pitch, uint32_t offset,
                    char *err, size_t errlen) {
	VkFormat fmt = fourcc_to_vk(fourcc);
	if (fmt == VK_FORMAT_UNDEFINED) {
		set_err(err, errlen, "不支持的 DRM fourcc 0x%08x", fourcc);
		return NULL;
	}
	vk_image *img = calloc(1, sizeof(*img));
	if (!img) {
		set_err(err, errlen, "内存不足");
		return NULL;
	}

	VkSubresourceLayout plane = {
		.offset = offset,
		.size = 0,
		.rowPitch = pitch,
		.arrayPitch = 0,
		.depthPitch = 0,
	};
	VkImageDrmFormatModifierExplicitCreateInfoEXT mod = {
		.sType = VK_STRUCTURE_TYPE_IMAGE_DRM_FORMAT_MODIFIER_EXPLICIT_CREATE_INFO_EXT,
		.drmFormatModifier = modifier,
		.drmFormatModifierPlaneCount = 1,
		.pPlaneLayouts = &plane,
	};
	VkExternalMemoryImageCreateInfo ext = {
		.sType = VK_STRUCTURE_TYPE_EXTERNAL_MEMORY_IMAGE_CREATE_INFO,
		.pNext = &mod,
		.handleTypes = VK_EXTERNAL_MEMORY_HANDLE_TYPE_DMA_BUF_BIT_EXT,
	};
	VkImageCreateInfo ci = {
		.sType = VK_STRUCTURE_TYPE_IMAGE_CREATE_INFO,
		.pNext = &ext,
		.imageType = VK_IMAGE_TYPE_2D,
		.format = fmt,
		.extent = {width, height, 1},
		.mipLevels = 1,
		.arrayLayers = 1,
		.samples = VK_SAMPLE_COUNT_1_BIT,
		.tiling = VK_IMAGE_TILING_DRM_FORMAT_MODIFIER_EXT,
		.usage = VK_IMAGE_USAGE_SAMPLED_BIT,
		.sharingMode = VK_SHARING_MODE_EXCLUSIVE,
		.initialLayout = VK_IMAGE_LAYOUT_GENERAL,
	};
	VkResult r = vkCreateImage(c->dev, &ci, NULL, &img->image);
	if (r != VK_SUCCESS) {
		set_err(err, errlen, "vkCreateImage: %d", r);
		goto fail;
	}

	VkMemoryRequirements req;
	vkGetImageMemoryRequirements(c->dev, img->image, &req);

	VkPhysicalDeviceMemoryProperties mp;
	vkGetPhysicalDeviceMemoryProperties(c->phys, &mp);
	int type = -1;
	for (uint32_t i = 0; i < mp.memoryTypeCount; i++) {
		if (!(req.memoryTypeBits & (1u << i))) continue;
		if (mp.memoryTypes[i].propertyFlags & VK_MEMORY_PROPERTY_DEVICE_LOCAL_BIT) {
			type = (int)i;
			break;
		}
	}
	if (type < 0) {
		for (uint32_t i = 0; i < mp.memoryTypeCount; i++)
			if (req.memoryTypeBits & (1u << i)) {
				type = (int)i;
				break;
			}
	}
	if (type < 0) {
		set_err(err, errlen, "找不到可用的内存类型");
		goto fail;
	}

	/* 驱动接管 fd 所有权,dup 一份交给它,调用方的 fd 照常关闭。 */
	int dfd = fcntl(fd, F_DUPFD_CLOEXEC, 0);
	if (dfd < 0) {
		set_err(err, errlen, "dup dmabuf fd: %s", strerror(errno));
		goto fail;
	}
	VkImportMemoryFdInfoKHR imp = {
		.sType = VK_STRUCTURE_TYPE_IMPORT_MEMORY_FD_INFO_KHR,
		.handleType = VK_EXTERNAL_MEMORY_HANDLE_TYPE_DMA_BUF_BIT_EXT,
		.fd = dfd,
	};
	VkMemoryDedicatedAllocateInfo ded = {
		.sType = VK_STRUCTURE_TYPE_MEMORY_DEDICATED_ALLOCATE_INFO,
		.pNext = &imp,
		.image = img->image,
	};
	VkMemoryAllocateInfo ai = {
		.sType = VK_STRUCTURE_TYPE_MEMORY_ALLOCATE_INFO,
		.pNext = &ded,
		.allocationSize = req.size,
		.memoryTypeIndex = (uint32_t)type,
	};
	r = vkAllocateMemory(c->dev, &ai, NULL, &img->mem);
	if (r != VK_SUCCESS) {
		close(dfd);
		set_err(err, errlen, "vkAllocateMemory(导入 dmabuf): %d", r);
		goto fail;
	}
	r = vkBindImageMemory(c->dev, img->image, img->mem, 0);
	if (r != VK_SUCCESS) {
		set_err(err, errlen, "vkBindImageMemory: %d", r);
		goto fail;
	}

	VkImageViewCreateInfo vci = {
		.sType = VK_STRUCTURE_TYPE_IMAGE_VIEW_CREATE_INFO,
		.image = img->image,
		.viewType = VK_IMAGE_VIEW_TYPE_2D,
		.format = fmt,
		.subresourceRange = {VK_IMAGE_ASPECT_COLOR_BIT, 0, 1, 0, 1},
	};
	r = vkCreateImageView(c->dev, &vci, NULL, &img->view);
	if (r != VK_SUCCESS) {
		set_err(err, errlen, "vkCreateImageView: %d", r);
		goto fail;
	}
	return img;

fail:
	vk_image_free(c, img);
	return NULL;
}

void vk_image_free(vk_ctx *c, vk_image *img) {
	if (!c || !img) return;
	if (c->dev) {
		if (img->view) vkDestroyImageView(c->dev, img->view, NULL);
		if (img->image) vkDestroyImage(c->dev, img->image, NULL);
		if (img->mem) vkFreeMemory(c->dev, img->mem, NULL);
	}
	free(img);
}

vk_pipe *vk_pipe_new(vk_ctx *c, const uint8_t *spirv, size_t spirv_len, uint32_t push_size,
                     char *err, size_t errlen) {
	if (spirv_len == 0 || spirv_len % 4 != 0 || push_size > 128) {
		set_err(err, errlen, "参数不合法(spirv_len=%zu push_size=%u)", spirv_len, push_size);
		return NULL;
	}
	vk_pipe *p = calloc(1, sizeof(*p));
	if (!p) {
		set_err(err, errlen, "内存不足");
		return NULL;
	}

	VkShaderModuleCreateInfo smci = {
		.sType = VK_STRUCTURE_TYPE_SHADER_MODULE_CREATE_INFO,
		.codeSize = spirv_len,
		.pCode = (const uint32_t *)spirv,
	};
	VkResult r = vkCreateShaderModule(c->dev, &smci, NULL, &p->module);
	if (r != VK_SUCCESS) {
		set_err(err, errlen, "vkCreateShaderModule: %d", r);
		goto fail;
	}

	VkDescriptorSetLayoutBinding binds[2] = {
		{.binding = 0,
		 .descriptorType = VK_DESCRIPTOR_TYPE_COMBINED_IMAGE_SAMPLER,
		 .descriptorCount = 1,
		 .stageFlags = VK_SHADER_STAGE_COMPUTE_BIT},
		{.binding = 1,
		 .descriptorType = VK_DESCRIPTOR_TYPE_STORAGE_BUFFER,
		 .descriptorCount = 1,
		 .stageFlags = VK_SHADER_STAGE_COMPUTE_BIT},
	};
	VkDescriptorSetLayoutCreateInfo dslci = {
		.sType = VK_STRUCTURE_TYPE_DESCRIPTOR_SET_LAYOUT_CREATE_INFO,
		.bindingCount = 2,
		.pBindings = binds,
	};
	if (vkCreateDescriptorSetLayout(c->dev, &dslci, NULL, &p->dsl) != VK_SUCCESS) {
		set_err(err, errlen, "vkCreateDescriptorSetLayout 失败");
		goto fail;
	}

	VkPushConstantRange pcr = {
		.stageFlags = VK_SHADER_STAGE_COMPUTE_BIT,
		.offset = 0,
		.size = push_size,
	};
	VkPipelineLayoutCreateInfo plci = {
		.sType = VK_STRUCTURE_TYPE_PIPELINE_LAYOUT_CREATE_INFO,
		.setLayoutCount = 1,
		.pSetLayouts = &p->dsl,
		.pushConstantRangeCount = push_size ? 1 : 0,
		.pPushConstantRanges = push_size ? &pcr : NULL,
	};
	if (vkCreatePipelineLayout(c->dev, &plci, NULL, &p->layout) != VK_SUCCESS) {
		set_err(err, errlen, "vkCreatePipelineLayout 失败");
		goto fail;
	}

	VkComputePipelineCreateInfo cpi = {
		.sType = VK_STRUCTURE_TYPE_COMPUTE_PIPELINE_CREATE_INFO,
		.stage = {
			.sType = VK_STRUCTURE_TYPE_PIPELINE_SHADER_STAGE_CREATE_INFO,
			.stage = VK_SHADER_STAGE_COMPUTE_BIT,
			.module = p->module,
			.pName = "main",
		},
		.layout = p->layout,
	};
	r = vkCreateComputePipelines(c->dev, VK_NULL_HANDLE, 1, &cpi, NULL, &p->pipeline);
	if (r != VK_SUCCESS) {
		set_err(err, errlen, "vkCreateComputePipelines: %d", r);
		goto fail;
	}

	VkDescriptorSetAllocateInfo dsai = {
		.sType = VK_STRUCTURE_TYPE_DESCRIPTOR_SET_ALLOCATE_INFO,
		.descriptorPool = c->desc_pool,
		.descriptorSetCount = 1,
		.pSetLayouts = &p->dsl,
	};
	r = vkAllocateDescriptorSets(c->dev, &dsai, &p->set);
	if (r != VK_SUCCESS) {
		set_err(err, errlen, "vkAllocateDescriptorSets: %d", r);
		goto fail;
	}
	p->push_size = push_size;
	return p;

fail:
	vk_pipe_free(c, p);
	return NULL;
}

void vk_pipe_free(vk_ctx *c, vk_pipe *p) {
	if (!c || !p) return;
	if (c->dev) {
		if (p->set) vkFreeDescriptorSets(c->dev, c->desc_pool, 1, &p->set);
		if (p->pipeline) vkDestroyPipeline(c->dev, p->pipeline, NULL);
		if (p->layout) vkDestroyPipelineLayout(c->dev, p->layout, NULL);
		if (p->dsl) vkDestroyDescriptorSetLayout(c->dev, p->dsl, NULL);
		if (p->module) vkDestroyShaderModule(c->dev, p->module, NULL);
	}
	free(p);
}

static int ensure_out(vk_ctx *c, uint32_t size, char *err, size_t errlen) {
	if (c->out_buf && c->out_cap >= size) return 0;
	if (c->out_buf) {
		vkDeviceWaitIdle(c->dev);
		vkUnmapMemory(c->dev, c->out_mem);
		vkDestroyBuffer(c->dev, c->out_buf, NULL);
		vkFreeMemory(c->dev, c->out_mem, NULL);
		c->out_buf = VK_NULL_HANDLE;
		c->out_mem = VK_NULL_HANDLE;
		c->out_map = NULL;
		c->out_cap = 0;
	}

	VkBufferCreateInfo bci = {
		.sType = VK_STRUCTURE_TYPE_BUFFER_CREATE_INFO,
		.size = size,
		.usage = VK_BUFFER_USAGE_STORAGE_BUFFER_BIT,
		.sharingMode = VK_SHARING_MODE_EXCLUSIVE,
	};
	if (vkCreateBuffer(c->dev, &bci, NULL, &c->out_buf) != VK_SUCCESS) {
		set_err(err, errlen, "vkCreateBuffer(输出)失败");
		return -1;
	}
	VkMemoryRequirements req;
	vkGetBufferMemoryRequirements(c->dev, c->out_buf, &req);
	VkPhysicalDeviceMemoryProperties mp;
	vkGetPhysicalDeviceMemoryProperties(c->phys, &mp);
	int type = -1;
	c->out_coherent = false;
	for (uint32_t i = 0; i < mp.memoryTypeCount; i++) {
		if (!(req.memoryTypeBits & (1u << i))) continue;
		VkMemoryPropertyFlags f = mp.memoryTypes[i].propertyFlags;
		if ((f & (VK_MEMORY_PROPERTY_HOST_VISIBLE_BIT | VK_MEMORY_PROPERTY_HOST_COHERENT_BIT)) ==
		    (VK_MEMORY_PROPERTY_HOST_VISIBLE_BIT | VK_MEMORY_PROPERTY_HOST_COHERENT_BIT)) {
			type = (int)i;
			c->out_coherent = true;
			break;
		}
	}
	if (type < 0) {
		for (uint32_t i = 0; i < mp.memoryTypeCount; i++) {
			if (!(req.memoryTypeBits & (1u << i))) continue;
			if (mp.memoryTypes[i].propertyFlags & VK_MEMORY_PROPERTY_HOST_VISIBLE_BIT) {
				type = (int)i;
				break;
			}
		}
	}
	if (type < 0) {
		set_err(err, errlen, "找不到 host 可见内存类型");
		return -1;
	}
	VkMemoryAllocateInfo ai = {
		.sType = VK_STRUCTURE_TYPE_MEMORY_ALLOCATE_INFO,
		.allocationSize = req.size,
		.memoryTypeIndex = (uint32_t)type,
	};
	if (vkAllocateMemory(c->dev, &ai, NULL, &c->out_mem) != VK_SUCCESS) {
		set_err(err, errlen, "vkAllocateMemory(输出)失败");
		return -1;
	}
	if (vkBindBufferMemory(c->dev, c->out_buf, c->out_mem, 0) != VK_SUCCESS) {
		set_err(err, errlen, "vkBindBufferMemory(输出)失败");
		return -1;
	}
	void *map = NULL;
	if (vkMapMemory(c->dev, c->out_mem, 0, VK_WHOLE_SIZE, 0, &map) != VK_SUCCESS) {
		set_err(err, errlen, "vkMapMemory(输出)失败");
		return -1;
	}
	c->out_map = map;
	c->out_cap = size;
	return 0;
}

int vk_run(vk_ctx *c, vk_pipe *p, vk_image *src, const void *push, uint32_t push_size,
           uint32_t groups_x, uint32_t groups_y, uint32_t out_size,
           const uint8_t **out, char *err, size_t errlen) {
	if (push_size != p->push_size) {
		set_err(err, errlen, "push_size=%u 与管线的 %u 不一致", push_size, p->push_size);
		return -1;
	}
	if (groups_x == 0 || groups_y == 0 || out_size == 0) {
		set_err(err, errlen, "dispatch 参数不能为 0");
		return -1;
	}
	if (ensure_out(c, out_size, err, errlen) != 0) return -1;

	VkDescriptorImageInfo ii = {
		.sampler = c->sampler,
		.imageView = src->view,
		.imageLayout = VK_IMAGE_LAYOUT_GENERAL,
	};
	VkDescriptorBufferInfo bi = {
		.buffer = c->out_buf,
		.offset = 0,
		.range = out_size,
	};
	VkWriteDescriptorSet w[2] = {
		{
			.sType = VK_STRUCTURE_TYPE_WRITE_DESCRIPTOR_SET,
			.dstSet = p->set,
			.dstBinding = 0,
			.descriptorCount = 1,
			.descriptorType = VK_DESCRIPTOR_TYPE_COMBINED_IMAGE_SAMPLER,
			.pImageInfo = &ii,
		},
		{
			.sType = VK_STRUCTURE_TYPE_WRITE_DESCRIPTOR_SET,
			.dstSet = p->set,
			.dstBinding = 1,
			.descriptorCount = 1,
			.descriptorType = VK_DESCRIPTOR_TYPE_STORAGE_BUFFER,
			.pBufferInfo = &bi,
		},
	};
	vkUpdateDescriptorSets(c->dev, 2, w, 0, NULL);

	vkResetCommandBuffer(c->cmd, 0);
	VkCommandBufferBeginInfo cbbi = {
		.sType = VK_STRUCTURE_TYPE_COMMAND_BUFFER_BEGIN_INFO,
		.flags = VK_COMMAND_BUFFER_USAGE_ONE_TIME_SUBMIT_BIT,
	};
	if (vkBeginCommandBuffer(c->cmd, &cbbi) != VK_SUCCESS) {
		set_err(err, errlen, "vkBeginCommandBuffer 失败");
		return -1;
	}

	/* 队列族所有权转移:FOREIGN(合成器)→ 本队列(GENERAL → GENERAL)。 */
	VkImageMemoryBarrier acquire = {
		.sType = VK_STRUCTURE_TYPE_IMAGE_MEMORY_BARRIER,
		.srcAccessMask = 0,
		.dstAccessMask = VK_ACCESS_SHADER_READ_BIT,
		.oldLayout = VK_IMAGE_LAYOUT_GENERAL,
		.newLayout = VK_IMAGE_LAYOUT_GENERAL,
		.srcQueueFamilyIndex = VK_QUEUE_FAMILY_FOREIGN_EXT,
		.dstQueueFamilyIndex = c->queue_family,
		.image = src->image,
		.subresourceRange = {VK_IMAGE_ASPECT_COLOR_BIT, 0, 1, 0, 1},
	};
	vkCmdPipelineBarrier(c->cmd, VK_PIPELINE_STAGE_TOP_OF_PIPE_BIT,
	                     VK_PIPELINE_STAGE_COMPUTE_SHADER_BIT, 0, 0, NULL, 0, NULL, 1, &acquire);

	vkCmdBindPipeline(c->cmd, VK_PIPELINE_BIND_POINT_COMPUTE, p->pipeline);
	vkCmdBindDescriptorSets(c->cmd, VK_PIPELINE_BIND_POINT_COMPUTE, p->layout, 0, 1, &p->set, 0,
	                        NULL);
	if (push_size > 0)
		vkCmdPushConstants(c->cmd, p->layout, VK_SHADER_STAGE_COMPUTE_BIT, 0, push_size, push);
	vkCmdDispatch(c->cmd, groups_x, groups_y, 1);

	VkImageMemoryBarrier release = {
		.sType = VK_STRUCTURE_TYPE_IMAGE_MEMORY_BARRIER,
		.srcAccessMask = VK_ACCESS_SHADER_READ_BIT,
		.dstAccessMask = 0,
		.oldLayout = VK_IMAGE_LAYOUT_GENERAL,
		.newLayout = VK_IMAGE_LAYOUT_GENERAL,
		.srcQueueFamilyIndex = c->queue_family,
		.dstQueueFamilyIndex = VK_QUEUE_FAMILY_FOREIGN_EXT,
		.image = src->image,
		.subresourceRange = {VK_IMAGE_ASPECT_COLOR_BIT, 0, 1, 0, 1},
	};
	vkCmdPipelineBarrier(c->cmd, VK_PIPELINE_STAGE_COMPUTE_SHADER_BIT,
	                     VK_PIPELINE_STAGE_BOTTOM_OF_PIPE_BIT, 0, 0, NULL, 0, NULL, 1, &release);

	VkBufferMemoryBarrier host = {
		.sType = VK_STRUCTURE_TYPE_BUFFER_MEMORY_BARRIER,
		.srcAccessMask = VK_ACCESS_SHADER_WRITE_BIT,
		.dstAccessMask = VK_ACCESS_HOST_READ_BIT,
		.srcQueueFamilyIndex = VK_QUEUE_FAMILY_IGNORED,
		.dstQueueFamilyIndex = VK_QUEUE_FAMILY_IGNORED,
		.buffer = c->out_buf,
		.offset = 0,
		.size = out_size,
	};
	vkCmdPipelineBarrier(c->cmd, VK_PIPELINE_STAGE_COMPUTE_SHADER_BIT,
	                     VK_PIPELINE_STAGE_HOST_BIT, 0, 0, NULL, 1, &host, 0, NULL);

	VkResult r = vkEndCommandBuffer(c->cmd);
	if (r != VK_SUCCESS) {
		set_err(err, errlen, "vkEndCommandBuffer: %d", r);
		return -1;
	}

	vkResetFences(c->dev, 1, &c->fence);
	VkSubmitInfo si = {
		.sType = VK_STRUCTURE_TYPE_SUBMIT_INFO,
		.commandBufferCount = 1,
		.pCommandBuffers = &c->cmd,
	};
	r = vkQueueSubmit(c->queue, 1, &si, c->fence);
	if (r != VK_SUCCESS) {
		set_err(err, errlen, "vkQueueSubmit: %d", r);
		return -1;
	}
	r = vkWaitForFences(c->dev, 1, &c->fence, VK_TRUE, UINT64_MAX);
	if (r != VK_SUCCESS) {
		set_err(err, errlen, "vkWaitForFences: %d", r);
		return -1;
	}

	if (!c->out_coherent) {
		VkMappedMemoryRange mr = {
			.sType = VK_STRUCTURE_TYPE_MAPPED_MEMORY_RANGE,
			.memory = c->out_mem,
			.offset = 0,
			.size = VK_WHOLE_SIZE,
		};
		vkInvalidateMappedMemoryRanges(c->dev, 1, &mr);
	}
	*out = c->out_map;
	return 0;
}
