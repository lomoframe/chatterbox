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

FRAME_HOST ?= frame
FRAME_DIR  ?= Games/chatterbox

.PHONY: build frame deploy grab kmsprobe captureprobe captureprobe-arm64 omniprobe pipprobe pipprobe-arm64 ttsprobe ttsprobe-arm64 asrprobe asrprobe-arm64 opsprobe opsprobe-arm64 clickprobe clickprobe-arm64 speechbench speechbench-arm64 asr-weights spv clean

build:
	go build -o $(BIN) ./cmd/chatterbox

frame:
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o $(GRAB_FRAME) ./cmd/chatterbox-grab
	GOOS=linux GOARCH=arm64 CGO_ENABLED=1 CC=$(CC_ARM64) \
		./scripts/frame-env.sh $(SYS_ARM64) \
		go build -o $(FRAME) ./cmd/chatterbox

# 部署到 Steam Frame(参照 zuma):二进制放 ~/Games/chatterbox,图标进 hicolor
# 主题,写桌面条目,伸手头的应用列表里手动点开(不会自动启动)。
deploy: frame
	ssh $(FRAME_HOST) 'mkdir -p ~/$(FRAME_DIR) ~/.local/share/applications ~/.local/share/icons/hicolor/512x512/apps'
	-ssh $(FRAME_HOST) 'pkill -x chatterbox; sleep 1'
	scp $(FRAME) $(FRAME_HOST):$(FRAME_DIR)/chatterbox
	scp packaging/chatterbox-icon.png $(FRAME_HOST):.local/share/icons/hicolor/512x512/apps/chatterbox.png
	ssh $(FRAME_HOST) 'chmod +x ~/$(FRAME_DIR)/chatterbox'
	ssh $(FRAME_HOST) 'printf "%s\n" "[Desktop Entry]" "Type=Application" "Name=话痨" "GenericName=VR AI Companion" "Comment=VR 语音 AI 伴侣(ASR + 画面理解 + 语音回复)" "Exec=$$HOME/$(FRAME_DIR)/chatterbox -eye right -flip" "Icon=chatterbox" "Terminal=false" "Categories=Game;" "Keywords=vr;ai;assistant;voice;" "StartupWMClass=chatterbox" > ~/.local/share/applications/chatterbox.desktop'
	@sha256sum $(FRAME)
	ssh $(FRAME_HOST) 'sha256sum ~/$(FRAME_DIR)/chatterbox'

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

# 本地 ASR(Paraformer,go-speech):-tts 做 TTS→ASR 往返测试,或 -wav 识别 16k WAV
asrprobe:
	go build -o bin/asrprobe ./cmd/asrprobe

asrprobe-arm64:
	GOOS=linux GOARCH=arm64 CGO_ENABLED=1 CC=$(CC_ARM64) \
		./scripts/frame-env.sh $(SYS_ARM64) \
		go build -o bin/asrprobe-frame ./cmd/asrprobe

# 验证操作类技能:列出已安装程序/游戏,打开关闭程序/游戏,Chrome 打开网址/搜索
opsprobe:
	go build -o bin/opsprobe ./cmd/opsprobe

opsprobe-arm64:
	GOOS=linux GOARCH=arm64 CGO_ENABLED=1 CC=$(CC_ARM64) \
		./scripts/frame-env.sh $(SYS_ARM64) \
		go build -o bin/opsprobe-frame ./cmd/opsprobe

# 验证通用界面点击:X11 截图 / qwen4 视觉定位 / XTest 点击(依赖 X11/cgo)
clickprobe:
	go build -o bin/clickprobe ./cmd/clickprobe

clickprobe-arm64:
	GOOS=linux GOARCH=arm64 CGO_ENABLED=1 CC=$(CC_ARM64) \
		./scripts/frame-env.sh $(SYS_ARM64) \
		go build -o bin/clickprobe-frame ./cmd/clickprobe

# go-speech 四种引擎性能对比(Paraformer/Whisper、MeloTTS/Piper)
speechbench:
	go build -o bin/speechbench ./cmd/speechbench

speechbench-arm64:
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o bin/speechbench-frame ./cmd/speechbench

# 把 ~/.local/share/chatterbox/paraformer_weights 同步到 Frame(HF/ModelScope:
# getcharzp/go-speech 的 paraformer_weights:model.int8.onnx / tokens.txt / am.mvn,
# 可选 punctuation_model.onnx / punctuation_tokens.json)
ASR_WEIGHTS ?= $(HOME)/.local/share/chatterbox/paraformer_weights
asr-weights:
	ssh $(FRAME_HOST) 'mkdir -p ~/.local/share/chatterbox/paraformer_weights'
	rsync -av --partial $(ASR_WEIGHTS)/ $(FRAME_HOST):.local/share/chatterbox/paraformer_weights/

# 重新生成取画面着色器 SPIR-V(需要 glslc;生成物随仓库提交)
spv:
	glslc -O -fshader-stage=comp internal/capture/shaders/crop.comp -o internal/capture/shaders/crop.spv

clean:
	rm -rf bin
