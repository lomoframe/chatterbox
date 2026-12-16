//go:build linux && (amd64 || arm64)

// Package vk 是 Vulkan 的薄 cgo 封装,只覆盖取画面所需子集:
// 初始化设备 → 把 dmabuf 导入为 VkImage → 编译 compute 管线 → dispatch → 回读。
// pNext 链等结构体拼装放在 C 端 shim(vk.c),Go 侧只做参数传递与生命周期管理。
package vk

/*
#cgo LDFLAGS: -lvulkan
#include <stdlib.h>
#include "vk.h"
*/
import "C"

import (
	"errors"
	"fmt"
	"runtime"
	"unsafe"
)

// Device 持有一个支持 compute 与 dma-buf 导入的 Vulkan 逻辑设备。
type Device struct {
	ctx *C.vk_ctx
}

// Init 创建 Vulkan 实例并挑选设备:要求 compute 队列并支持
// VK_KHR_external_memory_fd / VK_EXT_external_memory_dma_buf /
// VK_EXT_image_drm_format_modifier 三个扩展。
func Init() (*Device, error) {
	var errbuf [512]C.char
	ctx := C.vk_ctx_new(&errbuf[0], C.size_t(len(errbuf)))
	if ctx == nil {
		return nil, fmt.Errorf("vulkan 初始化: %s", C.GoString(&errbuf[0]))
	}
	return &Device{ctx: ctx}, nil
}

// Close 销毁设备及其内部资源;调用前应已释放所有 Image/Pipeline。
func (d *Device) Close() {
	if d.ctx != nil {
		C.vk_ctx_free(d.ctx)
		d.ctx = nil
	}
}

// DMABuf 描述一个待导入的 dma-buf(字段与 kms.Exported 对应)。
type DMABuf struct {
	FD       int
	Width    int
	Height   int
	FourCC   uint32
	Modifier uint64
	Pitch    uint32
	Offset   uint32
}

// Image 是一张导入的 dmabuf 图像(VkImage + VkImageView)。
type Image struct {
	img *C.vk_image
}

// ImportImage 把 b.FD 指向的 dma-buf 零拷贝导入为 VkImage(保留原 modifier/tiling)。
// b.FD 仍归调用方所有(实现内部会 dup 一份交给驱动)。
func (d *Device) ImportImage(b DMABuf) (*Image, error) {
	var errbuf [512]C.char
	img := C.vk_import(d.ctx, C.int(b.FD),
		C.uint32_t(b.Width), C.uint32_t(b.Height),
		C.uint32_t(b.FourCC), C.uint64_t(b.Modifier),
		C.uint32_t(b.Pitch), C.uint32_t(b.Offset),
		&errbuf[0], C.size_t(len(errbuf)))
	if img == nil {
		return nil, fmt.Errorf("导入 dmabuf(%dx%d fourcc=0x%08x modifier=0x%x): %s",
			b.Width, b.Height, b.FourCC, b.Modifier, C.GoString(&errbuf[0]))
	}
	return &Image{img: img}, nil
}

// FreeImage 释放 Image。
func (d *Device) FreeImage(img *Image) {
	if img == nil || img.img == nil {
		return
	}
	C.vk_image_free(d.ctx, img.img)
	img.img = nil
}

// Pipeline 是编译好的 compute 管线。
type Pipeline struct {
	p *C.vk_pipe
}

// NewPipeline 从 SPIR-V 建 compute 管线。描述符布局约定:
// binding 0 = combined image sampler(sampler2D),binding 1 = storage buffer(uint[]);
// pushSize 是 push constants 的字节数(≤128;0 表示管线不用 push constants)。
func (d *Device) NewPipeline(spirv []byte, pushSize int) (*Pipeline, error) {
	if len(spirv) == 0 || len(spirv)%4 != 0 {
		return nil, errors.New("SPIR-V 长度必须非空且是 4 的倍数")
	}
	var errbuf [512]C.char
	p := C.vk_pipe_new(d.ctx, (*C.uint8_t)(unsafe.Pointer(&spirv[0])), C.size_t(len(spirv)),
		C.uint32_t(pushSize), &errbuf[0], C.size_t(len(errbuf)))
	runtime.KeepAlive(spirv)
	if p == nil {
		return nil, fmt.Errorf("创建 compute 管线: %s", C.GoString(&errbuf[0]))
	}
	return &Pipeline{p: p}, nil
}

// FreePipeline 释放 Pipeline。
func (d *Device) FreePipeline(p *Pipeline) {
	if p == nil || p.p == nil {
		return
	}
	C.vk_pipe_free(d.ctx, p.p)
	p.p = nil
}

// Run 对 src 执行管线 p 的一次 dispatch(gx×gy 个 8×8 工作组),
// 返回从 host 可见输出缓冲拷出的 outSize 字节。
func (d *Device) Run(p *Pipeline, src *Image, push []byte, gx, gy, outSize int) ([]byte, error) {
	if p == nil || p.p == nil || src == nil || src.img == nil {
		return nil, errors.New("Run: 管线或图像为空")
	}
	var pushPtr unsafe.Pointer
	if len(push) > 0 {
		pushPtr = unsafe.Pointer(&push[0])
	}
	var errbuf [512]C.char
	var out *C.uint8_t
	r := C.vk_run(d.ctx, p.p, src.img, pushPtr, C.uint32_t(len(push)),
		C.uint32_t(gx), C.uint32_t(gy), C.uint32_t(outSize),
		&out, &errbuf[0], C.size_t(len(errbuf)))
	runtime.KeepAlive(push)
	runtime.KeepAlive(src)
	if r != 0 {
		return nil, fmt.Errorf("dispatch: %s", C.GoString(&errbuf[0]))
	}
	return C.GoBytes(unsafe.Pointer(out), C.int(outSize)), nil
}
