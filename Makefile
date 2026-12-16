# chatterbox — Steam Frame VR AI 伴侣
# 约定参照 govr/zuma。当前桩为纯 Go;Phase 0 引入 cgo Vulkan 捕获后,
# frame 交叉编译需接 sysroot 环境(参照 govr scripts/frame-env.sh,
# 并给 ~/.local/aarch64-sysroot 补 arm64 vulkan headers/loader)。

BIN        := bin/chatterbox
FRAME      := bin/chatterbox-frame
GRAB       := bin/chatterbox-grab
GRAB_FRAME := bin/chatterbox-grab-frame
PROBE      := bin/captureprobe
PROBE_FRAME := bin/captureprobe-frame

CC_ARM64  ?= aarch64-linux-gnu-gcc
SYS_ARM64 ?= $(HOME)/.local/aarch64-sysroot

.PHONY: build frame grab kmsprobe captureprobe captureprobe-arm64 omniprobe pipprobe pipprobe-arm64 ttsprobe ttsprobe-arm64 spv clean

build:
	go build -o $(BIN) ./cmd/chatterbox

frame:
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o $(GRAB_FRAME) ./cmd/chatterbox-grab
	GOOS=linux GOARCH=arm64 CGO_ENABLED=1 CC=$(CC_ARM64) \
		./scripts/frame-env.sh $(SYS_ARM64) \
		go build -o $(FRAME) ./cmd/chatterbox

# 特权 helper(fb id → dmabuf);安装见 scripts/install-helper.sh
grab:
	go build -o $(GRAB) ./cmd/chatterbox-grab

# Phase 0 验证工具:探测 DRM 显示输出并采样 vblank(见 docs/capture-plan.md)
kmsprobe:
	go build -o bin/kmsprobe ./cmd/kmsprobe

# Phase 0 验证工具:抓一帧扫描画面写成 PNG(真机验证 internal/capture)
captureprobe:
	go build -o $(PROBE) ./cmd/captureprobe

# capture 是 cgo(Vulkan)程序,arm64 交叉编译走 sysroot(见 scripts/frame-env.sh)
captureprobe-arm64:
	GOOS=linux GOARCH=arm64 CGO_ENABLED=1 CC=$(CC_ARM64) \
		./scripts/frame-env.sh $(SYS_ARM64) \
		go build -o $(PROBE_FRAME) ./cmd/captureprobe

# Phase 0/1 验证工具:给内网 Qwen3-Omni 发一条消息(可带图;实测关 thinking ≈2.4s)
omniprobe:
	go build -o bin/omniprobe ./cmd/omniprobe

# Phase 0-2 验证工具:采麦克风 PCM / 播正弦波(真机验证 internal/pipe)
pipprobe:
	go build -o bin/pipprobe ./cmd/pipprobe

# pipe 是 cgo(PipeWire)程序,arm64 交叉编译走 sysroot(见 scripts/frame-env.sh)
pipprobe-arm64:
	GOOS=linux GOARCH=arm64 CGO_ENABLED=1 CC=$(CC_ARM64) \
		./scripts/frame-env.sh $(SYS_ARM64) \
		go build -o bin/pipprobe-frame ./cmd/pipprobe

# Phase 2 验证工具:本地 MeloTTS 合成(purego 加载 onnxruntime;经 pipe 播放所以走 cgo)
ttsprobe:
	go build -o bin/ttsprobe ./cmd/ttsprobe

ttsprobe-arm64:
	GOOS=linux GOARCH=arm64 CGO_ENABLED=1 CC=$(CC_ARM64) \
		./scripts/frame-env.sh $(SYS_ARM64) \
		go build -o bin/ttsprobe-frame ./cmd/ttsprobe

# 重新生成取画面着色器 SPIR-V(需要 glslc;生成物随仓库提交)
spv:
	glslc -O -fshader-stage=comp internal/capture/shaders/crop.comp -o internal/capture/shaders/crop.spv

clean:
	rm -rf bin
