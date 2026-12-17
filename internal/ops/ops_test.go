//go:build linux && (amd64 || arm64)

package ops

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"chatterbox/internal/skill"
)

const chromeDesktop = `[Desktop Entry]
Type=Application
Name=Google Chrome
Name[zh_CN]=Google Chrome
Exec=/usr/bin/flatpak run --branch=stable --arch=aarch64 --command=/app/bin/chrome --file-forwarding com.google.Chrome @@u %U @@
`
const telegramDesktop = `[Desktop Entry]
Type=Application
Name=Telegram
Exec=/usr/bin/flatpak run --branch=stable --arch=aarch64 --command=telegram-desktop org.telegram.desktop @@u %U @@
`

func writeTestFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func logScript(t *testing.T, logPath string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "fake.sh")
	writeTestFile(t, p, "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '"+logPath+"'\n", 0o755)
	return p
}

func flatpakScript(t *testing.T, logPath, psFile string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "flatpak.sh")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + logPath + "'\n" +
		"if [ \"$1\" = \"ps\" ]; then cat '" + psFile + "' 2>/dev/null; fi\n"
	writeTestFile(t, p, script, 0o755)
	return p
}

func waitLogContains(t *testing.T, path, sub string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(path); err == nil && strings.Contains(string(b), sub) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	b, _ := os.ReadFile(path)
	t.Fatalf("%s 未包含 %q,实际:\n%s", path, sub, string(b))
}

func logContains(t *testing.T, path, sub string) bool {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return strings.Contains(string(b), sub)
}

func newAppTestOps(t *testing.T, psOutput string) (*Ops, string, string, string) {
	t.Helper()
	root := t.TempDir()
	desk := filepath.Join(root, "applications")
	writeTestFile(t, filepath.Join(desk, "com.google.Chrome.desktop"), chromeDesktop, 0o644)
	writeTestFile(t, filepath.Join(desk, "org.telegram.desktop.desktop"), telegramDesktop, 0o644)
	writeTestFile(t, filepath.Join(desk, "hidden.desktop"), "[Desktop Entry]\nName=Hidden\nExec=/bin/true\nNoDisplay=true\n", 0o644)

	steamRoot := filepath.Join(root, "steam")
	writeTestFile(t, filepath.Join(steamRoot, "steamapps", ".keep"), "", 0o644)

	gioLog := filepath.Join(root, "gio.log")
	flatpakLog := filepath.Join(root, "flatpak.log")
	steamLog := filepath.Join(root, "steam.log")
	psFile := filepath.Join(root, "ps.txt")
	writeTestFile(t, psFile, psOutput, 0o644)

	o := New(Config{
		Home:        root,
		DesktopDirs: []string{desk},
		SteamRoot:   steamRoot,
		ProcDir:     filepath.Join(root, "proc"),
		GioBin:      logScript(t, gioLog),
		FlatpakBin:  flatpakScript(t, flatpakLog, psFile),
		SteamBin:    logScript(t, steamLog),
		StopWait:    30 * time.Millisecond,
	})
	return o, root, gioLog, flatpakLog
}

func TestOpenAppAndCloseConfirm(t *testing.T) {
	o, root, gioLog, flatpakLog := newAppTestOps(t, "com.google.Chrome\n")
	desktopPath := filepath.Join(o.cfg.DesktopDirs[0], "com.google.Chrome.desktop")

	msg, err := o.OpenApp("Chrome")
	if err != nil {
		t.Fatalf("OpenApp: %v", err)
	}
	if msg != "已打开 Google Chrome" {
		t.Errorf("OpenApp msg = %q", msg)
	}
	waitLogContains(t, gioLog, "launch "+desktopPath)

	if msg, err := o.OpenApp("浏览器"); err != nil || msg != "已打开 Google Chrome" {
		t.Errorf("OpenApp(浏览器) = %q, %v", msg, err)
	}
	if _, err := o.OpenApp("不存在的程序"); err == nil || !strings.Contains(err.Error(), "没有找到") {
		t.Errorf("未知程序错误 = %v", err)
	}

	r := skill.New()
	if err := o.Register(r); err != nil {
		t.Fatalf("Register: %v", err)
	}
	prompt := r.Prompt()
	for _, want := range []string{"open_app", "close_app", "open_game", "close_game", "open_url", "search_web", "Google Chrome"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("技能说明缺少 %q", want)
		}
	}

	// 关闭需要确认:第一次调用只挂起
	out, err := r.Run(skill.Call{Name: "close_app", Args: map[string]any{"name": "Chrome"}})
	if err != nil {
		t.Fatalf("close_app: %v", err)
	}
	if !strings.Contains(out, "尚未关闭 Google Chrome") {
		t.Errorf("close_app 提示 = %q", out)
	}
	if got := o.PendingLabel(); got != "关闭 Google Chrome" {
		t.Errorf("PendingLabel = %q", got)
	}
	if logContains(t, flatpakLog, "kill") {
		t.Errorf("确认前不应调用 flatpak kill")
	}

	if got, err := o.ConfirmPending(); err != nil || got != "已关闭 Google Chrome" {
		t.Fatalf("ConfirmPending = %q, %v", got, err)
	}
	if !logContains(t, flatpakLog, "ps --columns=application") || !logContains(t, flatpakLog, "kill com.google.Chrome") {
		t.Errorf("flatpak 调用日志不符合预期: %s", mustRead(t, flatpakLog))
	}

	// 未运行时直接报告状态,不建立待确认操作
	writeTestFile(t, filepath.Join(root, "ps.txt"), "", 0o644)
	if out, err := r.Run(skill.Call{Name: "close_app", Args: map[string]any{"name": "Telegram"}}); err != nil || out != "Telegram 当前没有运行" {
		t.Fatalf("未运行 close_app = %q, %v", out, err)
	}
	if o.PendingLabel() != "" {
		t.Errorf("未运行不应挂起确认: %q", o.PendingLabel())
	}

	// 通用“关闭应用”:按前台窗口 PID 的 FLATPAK_ID 匹配到 Chrome
	writeTestFile(t, filepath.Join(root, "ps.txt"), "com.google.Chrome\n", 0o644)
	writeTestFile(t, filepath.Join(root, "proc", "555", "environ"), "FLATPAK_ID=com.google.Chrome\x00", 0o644)
	o.cfg.ForegroundWindow = func() (Foreground, error) {
		return Foreground{ID: 0x100, PID: 555, Title: "Example Domain - Google Chrome", Class: "Google-chrome"}, nil
	}
	out, err = r.Run(skill.Call{Name: "close_app", Args: map[string]any{"name": "应用"}})
	if err != nil || !strings.Contains(out, "尚未关闭 Google Chrome") {
		t.Fatalf("close_app(应用) = %q, %v", out, err)
	}
	if got := o.PendingLabel(); got != "关闭 Google Chrome" {
		t.Errorf("通用应用 PendingLabel = %q", got)
	}
	if got, err := o.ConfirmPending(); err != nil || got != "已关闭 Google Chrome" {
		t.Fatalf("通用应用 ConfirmPending = %q, %v", got, err)
	}

	// 通用“关闭窗口”:无法匹配已安装程序时发 WM_DELETE_WINDOW 回调
	writeTestFile(t, filepath.Join(root, "proc", "777", "cmdline"), "/tmp/unknown-app\x00", 0o644)
	o.cfg.ForegroundWindow = func() (Foreground, error) {
		return Foreground{ID: 0x200, PID: 777, Title: "测试窗口", Class: "UnknownApp"}, nil
	}
	var closedID uint64
	o.cfg.CloseWindow = func(id uint64) error { closedID = id; return nil }
	o.cfg.WindowExists = func(id uint64) bool { return closedID != id }
	out, err = r.Run(skill.Call{Name: "close_app", Args: map[string]any{"name": "窗口"}})
	if err != nil || !strings.Contains(out, "尚未关闭 窗口「测试窗口」") {
		t.Fatalf("close_app(窗口) = %q, %v", out, err)
	}
	if got, err := o.ConfirmPending(); err != nil || got != "已关闭窗口「测试窗口」" {
		t.Fatalf("通用窗口 ConfirmPending = %q, %v", got, err)
	}
	if closedID != 0x200 {
		t.Errorf("CloseWindow id = %#x,期望 0x200", closedID)
	}

	// SteamVR 自身窗口不应被误关
	o.cfg.ForegroundWindow = func() (Foreground, error) {
		return Foreground{ID: 0x300, PID: 888, Title: "SteamVR", Class: "SteamVR"}, nil
	}
	if out, err := r.Run(skill.Call{Name: "close_app", Args: map[string]any{"name": "窗口"}}); err != nil || out != "当前窗口不支持关闭" {
		t.Fatalf("SteamVR 窗口关闭应拒绝: %q, %v", out, err)
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(b)
}

func TestOpenURLAndSearch(t *testing.T) {
	o, root, gioLog, _ := newAppTestOps(t, "")
	desktopPath := filepath.Join(o.cfg.DesktopDirs[0], "com.google.Chrome.desktop")

	msg, err := o.OpenURL("example.com")
	if err != nil {
		t.Fatalf("OpenURL: %v", err)
	}
	if msg != "已在 Chrome 打开 https://example.com" {
		t.Errorf("OpenURL msg = %q", msg)
	}
	waitLogContains(t, gioLog, "launch "+desktopPath+" https://example.com")

	for _, bad := range []string{"", "ftp://x.com", "javascript:alert(1)"} {
		if _, err := o.OpenURL(bad); err == nil {
			t.Errorf("OpenURL(%q) 应失败", bad)
		}
	}

	if msg, err := o.SearchWeb("怪物猎人 攻略"); err != nil || !strings.Contains(msg, "怪物猎人 攻略") {
		t.Fatalf("SearchWeb = %q, %v", msg, err)
	}
	waitLogContains(t, gioLog, "https://www.baidu.com/s?wd=%E6%80%AA%E7%89%A9%E7%8C%8E%E4%BA%BA+%E6%94%BB%E7%95%A5")

	// 没有 Chrome 时给出明确错误
	noChrome := New(Config{Home: root, DesktopDirs: []string{filepath.Join(root, "empty")}, SteamRoot: filepath.Join(root, "steam"), ProcDir: filepath.Join(root, "proc"), GioBin: o.cfg.GioBin})
	if _, err := noChrome.OpenURL("example.com"); err == nil || !strings.Contains(err.Error(), "没有找到 Chrome") {
		t.Errorf("无 Chrome 错误 = %v", err)
	}
}

func TestGamesOpenClose(t *testing.T) {
	root := t.TempDir()
	desk := filepath.Join(root, "applications")
	writeTestFile(t, filepath.Join(desk, "Beat Saber.desktop"), "[Desktop Entry]\nType=Application\nName=Beat Saber\nExec=steam steam://rungameid/620980\n", 0o644)
	writeTestFile(t, filepath.Join(desk, "over the hill.desktop"), "[Desktop Entry]\nType=Application\nName=越过山丘 over the hill\nExec=steam steam://rungameid/2929250\n", 0o644)
	writeTestFile(t, filepath.Join(desk, "chatterbox.desktop"), "[Desktop Entry]\nType=Application\nName=话痨\nExec="+filepath.Join(root, "fakeapp")+"\n", 0o644)

	steamRoot := filepath.Join(root, "steam")
	writeACF := func(id, name string) {
		writeTestFile(t, filepath.Join(steamRoot, "steamapps", "appmanifest_"+id+".acf"),
			"\"AppState\"\n{\n\t\"appid\"\t\t\""+id+"\"\n\t\"name\"\t\t\""+name+"\"\n\t\"installdir\"\t\t\""+name+"\"\n}\n", 0o644)
	}
	writeACF("620980", "Beat Saber")
	writeACF("2929250", "over the hill")
	writeACF("450390", "The Lab")
	writeACF("546560", "Half-Life: Alyx")
	writeACF("658920", "Half-Life 2: VR Mod")
	writeACF("228980", "Steamworks Common Redistributables")
	writeACF("4427310", "Proton Experimental (ARM64)")

	proc := filepath.Join(root, "proc")
	writeTestFile(t, filepath.Join(proc, "111", "environ"), "SteamAppId=620980\x00PATH=/bin\x00", 0o644)
	writeTestFile(t, filepath.Join(proc, "222", "environ"), "SteamGameId=2929250\x00", 0o644)
	writeTestFile(t, filepath.Join(proc, "333", "environ"), "SteamAppId=250820\x00", 0o644)

	var mu sync.Mutex
	alive := map[int]bool{111: true, 222: true, 333: true}
	killed := map[int][]syscall.Signal{}
	steamLog := filepath.Join(root, "steam.log")
	o := New(Config{
		Home:        root,
		DesktopDirs: []string{desk},
		SteamRoot:   steamRoot,
		ProcDir:     proc,
		SteamBin:    logScript(t, steamLog),
		StopWait:    50 * time.Millisecond,
		Alive: func(pid int) bool {
			mu.Lock()
			defer mu.Unlock()
			return alive[pid]
		},
		Kill: func(pid int, sig syscall.Signal) error {
			mu.Lock()
			defer mu.Unlock()
			killed[pid] = append(killed[pid], sig)
			if sig == syscall.SIGTERM || sig == syscall.SIGKILL {
				delete(alive, pid)
				_ = os.Remove(filepath.Join(proc, strconv.Itoa(pid), "environ"))
			}
			return nil
		},
	})

	games := o.discoverGames()
	for _, g := range games {
		if strings.Contains(g.Name, "Steamworks") || strings.Contains(g.Name, "Proton") {
			t.Errorf("工具条目不应出现在游戏列表: %+v", g)
		}
	}
	g, err := findGame(games, "越过山丘")
	if err != nil || g.ID != "2929250" {
		t.Fatalf("中文别名匹配 = %+v, %v", g, err)
	}
	if _, err := findGame(games, "Half-Life"); err == nil || !strings.Contains(err.Error(), "多个游戏") {
		t.Errorf("歧义游戏错误 = %v", err)
	}
	if _, err := findGame(games, "不存在"); err == nil || !strings.Contains(err.Error(), "已安装游戏") {
		t.Errorf("未知游戏错误 = %v", err)
	}

	if msg, err := o.OpenGame("The Lab"); err != nil || msg != "正在启动游戏「The Lab」" {
		t.Fatalf("OpenGame = %q, %v", msg, err)
	}
	waitLogContains(t, steamLog, "steam://rungameid/450390")
	if msg, err := o.OpenGame("Beat Saber"); err != nil || !strings.Contains(msg, "已经在运行") {
		t.Fatalf("OpenGame 运行中 = %q, %v", msg, err)
	}

	r := skill.New()
	if err := o.Register(r); err != nil {
		t.Fatalf("Register: %v", err)
	}
	out, err := r.Run(skill.Call{Name: "close_game", Args: map[string]any{"name": "Beat Saber"}})
	if err != nil || !strings.Contains(out, "尚未关闭游戏 Beat Saber") {
		t.Fatalf("close_game = %q, %v", out, err)
	}
	if got := o.PendingLabel(); got != "关闭游戏 Beat Saber" {
		t.Errorf("PendingLabel = %q", got)
	}
	if got, err := o.ConfirmPending(); err != nil || got != "已关闭游戏「Beat Saber」" {
		t.Fatalf("ConfirmPending = %q, %v", got, err)
	}
	mu.Lock()
	if len(killed[111]) == 0 || killed[111][0] != syscall.SIGTERM {
		t.Errorf("未向游戏进程 111 发送 SIGTERM: %v", killed[111])
	}
	if len(killed[222]) != 0 || len(killed[333]) != 0 {
		t.Errorf("误杀了其它进程: 222=%v 333=%v", killed[222], killed[333])
	}
	mu.Unlock()

	// 只剩“越过山丘”在运行时,通用名字“游戏”应自动选中它
	out, err = r.Run(skill.Call{Name: "close_game", Args: map[string]any{"name": "游戏"}})
	if err != nil || !strings.Contains(out, "尚未关闭游戏 越过山丘 over the hill") {
		t.Fatalf("close_game(游戏) = %q, %v", out, err)
	}
	if got, err := o.ConfirmPending(); err != nil || got != "已关闭游戏「越过山丘 over the hill」" {
		t.Fatalf("通用 close_game ConfirmPending = %q, %v", got, err)
	}
	mu.Lock()
	if len(killed[222]) == 0 || killed[222][0] != syscall.SIGTERM {
		t.Errorf("通用关闭未向游戏进程 222 发送 SIGTERM: %v", killed[222])
	}
	mu.Unlock()

	if out, err := r.Run(skill.Call{Name: "close_game", Args: map[string]any{"name": "游戏"}}); err != nil || out != "当前没有正在运行的游戏" {
		t.Fatalf("没有游戏运行时 close_game(游戏) = %q, %v", out, err)
	}
	if out, err := r.Run(skill.Call{Name: "close_game", Args: map[string]any{"name": "Beat Saber"}}); err != nil || out != "游戏「Beat Saber」当前没有运行" {
		t.Fatalf("未运行游戏 close_game = %q, %v", out, err)
	}
	if o.PendingLabel() != "" {
		t.Errorf("不应留下挂起操作: %q", o.PendingLabel())
	}
}

func TestCloseLocalAppByProcess(t *testing.T) {
	root := t.TempDir()
	desk := filepath.Join(root, "applications")
	fakeApp := filepath.Join(root, "fakeapp")
	writeTestFile(t, fakeApp, "#!/bin/sh\n", 0o755)
	writeTestFile(t, filepath.Join(desk, "notes.desktop"), "[Desktop Entry]\nType=Application\nName=Notes\nExec="+fakeApp+" %U\n", 0o644)
	steamRoot := filepath.Join(root, "steam")
	writeTestFile(t, filepath.Join(steamRoot, "steamapps", ".keep"), "", 0o644)
	proc := filepath.Join(root, "proc")
	writeTestFile(t, filepath.Join(proc, "444", "cmdline"), fakeApp+"\x00--new\x00", 0o644)

	var mu sync.Mutex
	alive := true
	var gotSig syscall.Signal
	o := New(Config{
		Home:        root,
		DesktopDirs: []string{desk},
		SteamRoot:   steamRoot,
		ProcDir:     proc,
		StopWait:    50 * time.Millisecond,
		Alive: func(int) bool {
			mu.Lock()
			defer mu.Unlock()
			return alive
		},
		Kill: func(pid int, sig syscall.Signal) error {
			mu.Lock()
			defer mu.Unlock()
			if pid != 444 {
				t.Errorf("kill pid = %d", pid)
			}
			gotSig = sig
			alive = false
			return nil
		},
	})
	r := skill.New()
	if err := o.Register(r); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if _, err := r.Run(skill.Call{Name: "close_app", Args: map[string]any{"name": "Notes"}}); err != nil {
		t.Fatalf("close_app: %v", err)
	}
	if got, err := o.ConfirmPending(); err != nil || got != "已关闭 Notes" {
		t.Fatalf("ConfirmPending = %q, %v", got, err)
	}
	mu.Lock()
	if gotSig != syscall.SIGTERM {
		t.Errorf("信号 = %v", gotSig)
	}
	mu.Unlock()

	// 不允许关闭话痨自身
	self, _ := os.Executable()
	if !o.isSelfExec(self) {
		t.Errorf("isSelfExec(%q) = false", self)
	}
}
