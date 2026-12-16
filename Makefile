# chatterbox — Steam Frame VR AI 伴侣
# 约定参照 govr/zuma。当前桩为纯 Go;Phase 0 引入 cgo Vulkan 捕获后,
# frame 交叉编译需接 sysroot 环境(参照 govr scripts/frame-env.sh,
# 并给 ~/.local/aarch64-sysroot 补 arm64 vulkan headers/loader)。

BIN        := bin/chatterbox
FRAME      := bin/chatterbox-frame
GRAB       := bin/chatterbox-grab
GRAB_FRAME := bin/chatterbox-grab-frame

.PHONY: build frame grab kmsprobe spv clean

build:
	go build -o $(BIN) ./cmd/chatterbox

frame:
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o $(FRAME) ./cmd/chatterbox
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o $(GRAB_FRAME) ./cmd/chatterbox-grab

# 特权 helper(fb id → dmabuf);安装见 scripts/install-helper.sh
grab:
	go build -o $(GRAB) ./cmd/chatterbox-grab

# Phase 0 验证工具:探测 DRM 显示输出并采样 vblank(见 docs/capture-plan.md)
kmsprobe:
	go build -o bin/kmsprobe ./cmd/kmsprobe

# 重新生成取画面着色器 SPIR-V(需要 glslc;生成物随仓库提交)
spv:
	glslc -O -fshader-stage=comp internal/capture/shaders/crop.comp -o internal/capture/shaders/crop.spv

clean:
	rm -rf bin
