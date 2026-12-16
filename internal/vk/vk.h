#ifndef CHATTERBOX_VK_H
#define CHATTERBOX_VK_H

#include <stddef.h>
#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

typedef struct vk_ctx vk_ctx;
typedef struct vk_image vk_image;
typedef struct vk_pipe vk_pipe;

/* 初始化 Vulkan 实例/设备/队列/命令池;需 compute + dma-buf 导入相关三个扩展。 */
vk_ctx *vk_ctx_new(char *err, size_t errlen);
void vk_ctx_free(vk_ctx *c);

/* 把 dmabuf 导入为 VkImage(零拷贝,VK_EXT_image_drm_format_modifier 显式 modifier)。
   fd 的所有权仍归调用方(实现内部会 dup 一份)。 */
vk_image *vk_import(vk_ctx *c, int fd, uint32_t width, uint32_t height,
                    uint32_t fourcc, uint64_t modifier, uint32_t pitch, uint32_t offset,
                    char *err, size_t errlen);
void vk_image_free(vk_ctx *c, vk_image *img);

/* 从 SPIR-V 建 compute 管线。描述符布局约定:
   binding 0 = combined image sampler(sampler2D),binding 1 = storage buffer(uint[])。 */
vk_pipe *vk_pipe_new(vk_ctx *c, const uint8_t *spirv, size_t spirv_len, uint32_t push_size,
                     char *err, size_t errlen);
void vk_pipe_free(vk_ctx *c, vk_pipe *p);

/* 对 src 跑一次 p 的 dispatch(groups_x × groups_y 个工作组),输出(out_size 字节)
   在内部 host 可见缓冲里,*out 指向它(下次调用前有效)。成功返回 0。 */
int vk_run(vk_ctx *c, vk_pipe *p, vk_image *src, const void *push, uint32_t push_size,
           uint32_t groups_x, uint32_t groups_y, uint32_t out_size,
           const uint8_t **out, char *err, size_t errlen);

#ifdef __cplusplus
}
#endif

#endif
