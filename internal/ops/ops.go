// Package ops 是话痨的操作执行器(Phase 2):打开/关闭桌面程序、启动/关闭
// Steam 游戏，以及在 Chrome 中打开网址或搜索。
//
// 所有目标都从本机已安装的 .desktop 条目与 Steam appmanifest 解析出来，不把
// 模型生成的文本直接拼进 shell；关闭类操作先挂起，由 App 层完成语音确认后
// 才真正执行。
package ops

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"chatterbox/internal/skill"
)

// Foreground 是当前前台窗口信息(由 App 通过 X11 获取后注入)。
type Foreground struct {
	ID    uint64
	PID   int
	Title string
	Class string
}

// Config 是操作执行器的配置(零值使用本机默认位置与命令)。
type Config struct {
	Home        string
	DesktopDirs []string // .desktop 搜索目录
	SteamRoot   string   // Steam 根目录(含 steamapps);空 = 自动探测
	ProcDir     string   // 默认 /proc
	GioBin      string   // 默认 gio
	FlatpakBin  string   // 默认 flatpak
	SteamBin    string   // 默认 steam
	SearchBase  string   // 默认 https://www.baidu.com/s?wd=
	StopWait    time.Duration

	// 前台窗口与窗口关闭回调(由 App 接入 internal/input 的 X11 实现)。
	ForegroundWindow func() (Foreground, error)
	CloseWindow      func(id uint64) error
	WindowExists     func(id uint64) bool

	// 测试注入点:默认用 syscall.Kill(pid, 0) 与 syscall.Kill。
	Alive func(pid int) bool
	Kill  func(pid int, sig syscall.Signal) error
}

// Ops 是操作执行器实例。
type Ops struct {
	cfg Config

	mu      sync.Mutex
	pending *pendingOp
}

type pendingOp struct {
	label string
	run   func() (string, error)
}

// ConfirmResult 是模型对用户确认语句的判断结果。
type ConfirmResult int

const (
	ConfirmUnknown ConfirmResult = iota
	ConfirmYes
	ConfirmNo
)

// New 构造操作执行器。
func New(cfg Config) *Ops {
	if cfg.Home == "" {
		cfg.Home, _ = os.UserHomeDir()
	}
	if len(cfg.DesktopDirs) == 0 {
		cfg.DesktopDirs = defaultDesktopDirs(cfg.Home)
	}
	if cfg.ProcDir == "" {
		cfg.ProcDir = "/proc"
	}
	if cfg.GioBin == "" {
		cfg.GioBin = "gio"
	}
	if cfg.FlatpakBin == "" {
		cfg.FlatpakBin = "flatpak"
	}
	if cfg.SteamBin == "" {
		cfg.SteamBin = "steam"
	}
	if cfg.SearchBase == "" {
		cfg.SearchBase = "https://www.baidu.com/s?wd="
	}
	if cfg.StopWait <= 0 {
		cfg.StopWait = 2 * time.Second
	}
	if cfg.Alive == nil {
		cfg.Alive = func(pid int) bool { return syscall.Kill(pid, 0) == nil }
	}
	if cfg.Kill == nil {
		cfg.Kill = syscall.Kill
	}
	return &Ops{cfg: cfg}
}

// Register 把操作类技能注册进技能表。技能说明里带上当前已安装的程序/游戏名。
func (o *Ops) Register(r *skill.Registry) error {
	apps := o.discoverApps()
	games := o.discoverGames()

	appNames := make([]string, 0, len(apps))
	for _, a := range apps {
		appNames = append(appNames, a.Name)
	}
	gameNames := make([]string, 0, len(games))
	for _, g := range games {
		gameNames = append(gameNames, g.Name)
	}
	listApps := strings.Join(appNames, "、")
	listGames := strings.Join(gameNames, "、")

	defs := []skill.Def{
		{
			Name:        "open_app",
			Description: "打开电脑上的一个应用程序(例如 Chrome、Telegram、文本编辑器、GIMP 等)。用户说“打开/启动某个程序或应用”时调用。",
			Params:      `{"name": "<程序名>"}`,
			Run: func(args map[string]any) (string, error) {
				return o.OpenApp(argString(args, "name"))
			},
		},
		{
			Name:        "close_app",
			Description: "关闭一个正在运行的应用程序或窗口。用户说“关闭应用/关闭窗口/关掉这个窗口/关闭某个程序”时立即调用本技能;name 填程序名,不知道名字时常量填“应用”或“窗口”。确认流程由本技能返回的结果决定,不要自己先询问确认或直接说已关闭。",
			Params:      `{"name": "<程序名或 应用/窗口>"}`,
			Run: func(args map[string]any) (string, error) {
				name := argString(args, "name")
				var (
					target  string
					closeFn func() (string, error)
				)
				if isGenericAppName(name) {
					if o.cfg.ForegroundWindow == nil {
						return "当前没有可关闭的应用或窗口", nil
					}
					fg, err := o.cfg.ForegroundWindow()
					if err != nil || fg.ID == 0 {
						return "当前没有可关闭的应用或窗口", nil
					}
					curApps := o.discoverApps()
					if app, ok := o.findAppForForeground(fg, curApps); ok {
						if o.isSelfApp(app) {
							return "不能关闭话痨自己", nil
						}
						running, _ := o.appRunning(app)
						if !running {
							return app.Name + " 当前没有运行", nil
						}
						target = app.Name
						closeFn = func() (string, error) { return o.closeAppNow(app) }
					} else {
						if o.cfg.CloseWindow == nil || o.windowIsSteamVR(fg) {
							return "当前窗口不支持关闭", nil
						}
						title := strings.TrimSpace(fg.Title)
						if title == "" {
							title = strings.TrimSpace(fg.Class)
						}
						if title == "" {
							title = "当前窗口"
						}
						target = "窗口「" + title + "」"
						closeFn = func() (string, error) { return o.closeWindowNow(fg, title) }
					}
				} else {
					app, err := findApp(apps, name)
					if err != nil {
						return "", err
					}
					if o.isSelfApp(app) {
						return "不能关闭话痨自己", nil
					}
					running, err := o.appRunning(app)
					if err != nil {
						return "", err
					}
					if !running {
						return app.Name + " 当前没有运行", nil
					}
					target = app.Name
					closeFn = func() (string, error) { return o.closeAppNow(app) }
				}
				label := "关闭 " + target
				o.setPending(label, closeFn)
				return fmt.Sprintf("尚未关闭 %s。请先简短询问用户“确定要关闭 %s 吗？”,等待用户确认,不要声称已经关闭。", target, target), nil
			},
		},
		{
			Name:        "open_game",
			Description: "启动一个已安装的 Steam 游戏。用户说“打开/启动某个游戏”时调用。",
			Params:      `{"name": "<游戏名>"}`,
			Run: func(args map[string]any) (string, error) {
				return o.OpenGame(argString(args, "name"))
			},
		},
		{
			Name:        "close_game",
			Description: "关闭/退出一个正在运行的 Steam 游戏。用户说“关闭游戏/退出游戏/退出某个游戏”时立即调用本技能;name 填当前运行的游戏名,不知道名字时常量填“游戏”。确认流程由本技能返回的结果决定,不要自己先询问确认或直接说已关闭。",
			Params:      `{"name": "<游戏名或 游戏>"}`,
			Run: func(args map[string]any) (string, error) {
				name := argString(args, "name")
				var g game
				if name == "" || isGenericGameName(name) {
					runs := o.RunningGames()
					if len(runs) == 0 {
						return "当前没有正在运行的游戏", nil
					}
					if len(runs) > 1 {
						names := make([]string, 0, len(runs))
						for _, rg := range runs {
							names = append(names, rg.Name)
						}
						return "", fmt.Errorf("当前有多个游戏在运行: %s,请说清楚要退出哪一个", strings.Join(names, "、"))
					}
					g = runs[0]
				} else {
					var err error
					g, err = findGame(games, name)
					if err != nil {
						return "", err
					}
					if len(o.gamePIDs(g.ID)) == 0 {
						return "游戏「" + g.Name + "」当前没有运行", nil
					}
				}
				label := "关闭游戏 " + g.Name
				o.setPending(label, func() (string, error) { return o.closeGameNow(g) })
				return fmt.Sprintf("尚未关闭游戏 %s。请先简短询问用户“确定要关闭 %s 吗？”,等待用户确认,不要声称已经关闭。", g.Name, g.Name), nil
			},
		},
		{
			Name:        "open_url",
			Description: "在 Chrome 中打开指定网址。用户说“打开某个网站/网页/链接”时调用。",
			Params:      `{"url": "<完整网址,如 https://www.bilibili.com>"}`,
			Run: func(args map[string]any) (string, error) {
				return o.OpenURL(argString(args, "url"))
			},
		},
		{
			Name:        "search_web",
			Description: "在 Chrome 中搜索关键词。用户说“搜一下/查一下某内容”时调用。",
			Params:      `{"query": "<搜索关键词>"}`,
			Run: func(args map[string]any) (string, error) {
				return o.SearchWeb(argString(args, "query"))
			},
		},
	}
	if listApps != "" {
		for i := range defs {
			if defs[i].Name == "open_app" {
				defs[i].Description += " 已安装程序: " + listApps + "。"
			}
			if defs[i].Name == "close_app" {
				defs[i].Description += " 已安装程序: " + listApps + "。"
			}
		}
	}
	if listGames != "" {
		for i := range defs {
			if defs[i].Name == "open_game" {
				defs[i].Description += " 已安装游戏: " + listGames + "。"
			}
			if defs[i].Name == "close_game" {
				defs[i].Description += " 已安装游戏: " + listGames + "。"
			}
		}
	}
	for _, d := range defs {
		if err := r.Register(d); err != nil {
			return err
		}
	}
	return nil
}

func argString(args map[string]any, key string) string {
	v, ok := args[key]
	if !ok || v == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

// ---- 待确认的关闭操作 ----

func (o *Ops) setPending(label string, run func() (string, error)) {
	o.mu.Lock()
	o.pending = &pendingOp{label: label, run: run}
	o.mu.Unlock()
}

// SetPending 挂起一个需要用户语音确认的操作(Run 在 ConfirmPending 时执行)。
// 供其它技能模块(例如动态技能创建/删除)复用同一套确认流程。
func (o *Ops) SetPending(label string, run func() (string, error)) {
	o.setPending(label, run)
}

// PendingLabel 返回等待用户确认的操作描述;没有则返回空串。
func (o *Ops) PendingLabel() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.pending == nil {
		return ""
	}
	return o.pending.label
}

// ConfirmPending 执行挂起的关闭操作并清空挂起状态。
func (o *Ops) ConfirmPending() (string, error) {
	o.mu.Lock()
	p := o.pending
	o.pending = nil
	o.mu.Unlock()
	if p == nil {
		return "", nil
	}
	return p.run()
}

// CancelPending 取消挂起的关闭操作,返回被取消操作的描述。
func (o *Ops) CancelPending() string {
	o.mu.Lock()
	p := o.pending
	o.pending = nil
	o.mu.Unlock()
	if p == nil {
		return ""
	}
	return p.label
}

// ---- 桌面程序 ----

type desktopEntry struct {
	ID        string // 文件名去掉 .desktop
	Path      string // .desktop 文件路径
	Name      string
	Aliases   []string
	Exec      string
	GameID    string // steam://rungameid/<id>
	FlatpakID string // flatpak run ... <app-id>
}

func (o *Ops) discoverDesktopEntries() []desktopEntry {
	seen := map[string]bool{}
	var out []desktopEntry
	for _, dir := range o.cfg.DesktopDirs {
		items, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, it := range items {
			if it.IsDir() || !strings.HasSuffix(it.Name(), ".desktop") {
				continue
			}
			p := filepath.Join(dir, it.Name())
			e, ok := parseDesktopEntry(p)
			if !ok {
				continue
			}
			if seen[e.ID] {
				continue
			}
			seen[e.ID] = true
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (o *Ops) discoverApps() []desktopEntry {
	var apps []desktopEntry
	for _, e := range o.discoverDesktopEntries() {
		if e.GameID != "" {
			continue // Steam 游戏走 open_game/close_game
		}
		apps = append(apps, e)
	}
	return apps
}

func parseDesktopEntry(path string) (desktopEntry, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return desktopEntry{}, false
	}
	inEntry := false
	var (
		name      string
		aliases   []string
		execLine  string
		typeVal   string
		noDisplay bool
		hidden    bool
	)
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			inEntry = line == "[Desktop Entry]"
			continue
		}
		if !inEntry || line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		switch {
		case k == "Name":
			name = v
		case strings.HasPrefix(k, "Name["):
			if v != "" {
				aliases = append(aliases, v)
			}
		case k == "Exec":
			execLine = v
		case k == "Type":
			typeVal = v
		case k == "NoDisplay":
			noDisplay = strings.EqualFold(v, "true")
		case k == "Hidden":
			hidden = strings.EqualFold(v, "true")
		}
	}
	if name == "" || execLine == "" || noDisplay || hidden {
		return desktopEntry{}, false
	}
	if typeVal != "" && typeVal != "Application" {
		return desktopEntry{}, false
	}
	e := desktopEntry{
		ID:      strings.TrimSuffix(filepath.Base(path), ".desktop"),
		Path:    path,
		Name:    name,
		Aliases: dedupeStrings(append([]string{name}, aliases...)),
		Exec:    execLine,
	}
	e.GameID = parseSteamGameID(execLine)
	e.FlatpakID = parseFlatpakID(execLine)
	return e, true
}

var (
	steamGameIDRe = regexp.MustCompile(`steam://(?:rungameid|run)/(\d+)`)
	flatpakIDRe   = regexp.MustCompile(`^[A-Za-z0-9_-]+(\.[A-Za-z0-9_-]+)+$`)
)

func parseSteamGameID(execLine string) string {
	m := steamGameIDRe.FindStringSubmatch(execLine)
	if len(m) != 2 {
		return ""
	}
	return m[1]
}

func parseFlatpakID(execLine string) string {
	fields := splitExec(execLine)
	sawFlatpak, sawRun := false, false
	for _, f := range fields {
		if !sawFlatpak {
			if filepath.Base(f) == "flatpak" {
				sawFlatpak = true
			}
			continue
		}
		if !sawRun {
			if f == "run" {
				sawRun = true
			}
			continue
		}
		if strings.HasPrefix(f, "-") || strings.HasPrefix(f, "@") {
			continue
		}
		if flatpakIDRe.MatchString(f) {
			return f
		}
	}
	return ""
}

// splitExec 把 desktop Exec 行拆成 argv(支持单双引号与反斜杠转义)。
func splitExec(s string) []string {
	var out []string
	var cur strings.Builder
	var quote rune
	escaped := false
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	for _, r := range s {
		if escaped {
			cur.WriteRune(r)
			escaped = false
			continue
		}
		switch {
		case r == '\\' && quote != '\'':
			escaped = true
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '"' || r == '\'':
			quote = r
		case r == ' ' || r == '\t':
			flush()
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	return out
}

// matchName 给名字打分:精确 > 去空格精确 > 包含关系。返回 0 表示不匹配。
func matchName(query string, names []string) int {
	q := normName(query)
	if q == "" {
		return 0
	}
	qc := strings.ReplaceAll(q, " ", "")
	best := 0
	for _, raw := range names {
		n := normName(raw)
		if n == "" {
			continue
		}
		nc := strings.ReplaceAll(n, " ", "")
		score := 0
		switch {
		case q == n:
			score = 100
		case qc == nc:
			score = 95
		case len(q) >= 2 && strings.Contains(n, q):
			score = 60
		case len(n) >= 2 && strings.Contains(q, n):
			score = 50
		}
		if score > best {
			best = score
		}
	}
	return best
}

func normName(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	return strings.Join(strings.Fields(s), " ")
}

var appAliases = map[string]string{
	"浏览器":           "chrome",
	"谷歌浏览器":         "chrome",
	"google chrome": "chrome",
	"browser":       "chrome",
}

func findApp(apps []desktopEntry, query string) (desktopEntry, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return desktopEntry{}, fmt.Errorf("缺少程序名")
	}
	if target, ok := appAliases[normName(q)]; ok {
		q = target
	}
	best := 0
	var matches []desktopEntry
	for _, a := range apps {
		score := matchName(q, a.Aliases)
		if score == 0 {
			score = matchName(q, []string{a.ID})
		}
		if score > best {
			best = score
			matches = []desktopEntry{a}
		} else if score == best && score > 0 {
			matches = append(matches, a)
		}
	}
	if len(matches) == 0 {
		names := make([]string, 0, len(apps))
		for _, a := range apps {
			names = append(names, a.Name)
		}
		return desktopEntry{}, fmt.Errorf("没有找到已安装的程序「%s」;可用程序: %s", query, strings.Join(names, "、"))
	}
	if len(matches) > 1 {
		names := make([]string, 0, len(matches))
		for _, a := range matches {
			names = append(names, a.Name)
		}
		return desktopEntry{}, fmt.Errorf("「%s」匹配到多个程序: %s,请说清楚是哪一个", query, strings.Join(names, "、"))
	}
	return matches[0], nil
}

// OpenApp 打开一个桌面程序(通过 gio launch 解析 .desktop 中的 Exec)。
func (o *Ops) OpenApp(name string) (string, error) {
	app, err := findApp(o.discoverApps(), name)
	if err != nil {
		return "", err
	}
	if err := o.startDetached(o.cfg.GioBin, "launch", app.Path); err != nil {
		return "", fmt.Errorf("启动 %s 失败: %w", app.Name, err)
	}
	return "已打开 " + app.Name, nil
}

func isGenericAppName(name string) bool {
	switch normName(name) {
	case "", "应用", "程序", "应用程序", "当前应用", "当前程序", "这个应用", "这个程序",
		"窗口", "当前窗口", "这个窗口", "前台窗口", "当前前台窗口", "当前窗口的应用",
		"app", "application", "current app", "current application", "window", "current window", "this window":
		return true
	}
	return false
}

func (o *Ops) isSelfApp(app desktopEntry) bool {
	if app.FlatpakID != "" {
		return false
	}
	p := desktopExecPath(app.Exec)
	return p != "" && o.isSelfExec(p)
}

func (o *Ops) appRunning(app desktopEntry) (bool, error) {
	if app.FlatpakID != "" {
		out, err := o.runCapture(5*time.Second, o.cfg.FlatpakBin, "ps", "--columns=application")
		if err != nil {
			return false, fmt.Errorf("查询 flatpak 运行状态失败: %w", err)
		}
		for _, line := range strings.Split(out, "\n") {
			if strings.TrimSpace(line) == app.FlatpakID {
				return true, nil
			}
		}
		return false, nil
	}
	execPath := desktopExecPath(app.Exec)
	if execPath == "" {
		return false, nil
	}
	return len(o.findPIDsByExec(execPath)) > 0, nil
}

// ForegroundLabel 返回当前前台应用/窗口的简短名字(供路由与 system prompt 用)。
func (o *Ops) ForegroundLabel() string {
	if o.cfg.ForegroundWindow == nil {
		return ""
	}
	fg, err := o.cfg.ForegroundWindow()
	if err != nil || fg.ID == 0 {
		return ""
	}
	if app, ok := o.findAppForForeground(fg, o.discoverApps()); ok {
		return app.Name
	}
	if t := strings.TrimSpace(fg.Title); t != "" {
		return t
	}
	return strings.TrimSpace(fg.Class)
}

func (o *Ops) findAppForForeground(fg Foreground, apps []desktopEntry) (desktopEntry, bool) {
	if fid := o.procFlatpakID(fg.PID); fid != "" {
		for _, a := range apps {
			if a.FlatpakID == fid {
				return a, true
			}
		}
	}
	exe, cmd0, appimage := o.procExecInfo(fg.PID)
	for _, a := range apps {
		p := desktopExecPath(a.Exec)
		if p == "" {
			continue
		}
		if samePath(p, exe) || samePath(p, cmd0) || (appimage != "" && samePath(p, appimage)) {
			return a, true
		}
	}
	if cls := strings.TrimSpace(fg.Class); cls != "" {
		q := strings.ReplaceAll(cls, "-", " ")
		if app, err := findApp(apps, q); err == nil {
			return app, true
		}
	}
	return desktopEntry{}, false
}

func (o *Ops) procFlatpakID(pid int) string {
	for depth := 0; depth < 5 && pid > 1; depth++ {
		pdir := filepath.Join(o.cfg.ProcDir, strconv.Itoa(pid))
		if b, err := os.ReadFile(filepath.Join(pdir, "environ")); err == nil {
			for _, kv := range strings.Split(string(b), "\x00") {
				if strings.HasPrefix(kv, "FLATPAK_ID=") {
					return strings.TrimPrefix(kv, "FLATPAK_ID=")
				}
			}
		}
		pid = procPPID(o.cfg.ProcDir, pid)
	}
	return ""
}

func (o *Ops) procExecInfo(pid int) (exe, cmd0, appimage string) {
	if pid <= 1 {
		return "", "", ""
	}
	pdir := filepath.Join(o.cfg.ProcDir, strconv.Itoa(pid))
	if link, err := os.Readlink(filepath.Join(pdir, "exe")); err == nil {
		exe = link
	}
	if b, err := os.ReadFile(filepath.Join(pdir, "cmdline")); err == nil {
		parts := strings.Split(string(b), "\x00")
		if len(parts) > 0 {
			cmd0 = parts[0]
		}
	}
	if b, err := os.ReadFile(filepath.Join(pdir, "environ")); err == nil {
		for _, kv := range strings.Split(string(b), "\x00") {
			if strings.HasPrefix(kv, "APPIMAGE=") {
				appimage = strings.TrimPrefix(kv, "APPIMAGE=")
			}
		}
	}
	return exe, cmd0, appimage
}

func procPPID(procDir string, pid int) int {
	b, err := os.ReadFile(filepath.Join(procDir, strconv.Itoa(pid), "stat"))
	if err != nil {
		return 0
	}
	s := string(b)
	i := strings.LastIndex(s, ")")
	if i < 0 || i+1 >= len(s) {
		return 0
	}
	fields := strings.Fields(s[i+1:])
	if len(fields) < 2 {
		return 0
	}
	ppid, _ := strconv.Atoi(fields[1])
	return ppid
}

func samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	a, b = filepath.Clean(a), filepath.Clean(b)
	if a == b {
		return true
	}
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	return err1 == nil && err2 == nil && ra == rb
}

func (o *Ops) windowIsSteamVR(fg Foreground) bool {
	if strings.HasPrefix(strings.TrimSpace(fg.Title), "SteamVR") {
		return true
	}
	if fg.PID > 1 {
		if b, err := os.ReadFile(filepath.Join(o.cfg.ProcDir, strconv.Itoa(fg.PID), "cmdline")); err == nil {
			cmd := string(b)
			if strings.Contains(cmd, "steamwebhelper") || strings.Contains(cmd, "vrdashboard") || strings.Contains(cmd, "vrwebhelper") {
				return true
			}
		}
	}
	return false
}

func (o *Ops) closeWindowNow(fg Foreground, title string) (string, error) {
	if o.cfg.CloseWindow == nil {
		return "", fmt.Errorf("当前窗口不支持关闭")
	}
	if err := o.cfg.CloseWindow(fg.ID); err != nil {
		return "", fmt.Errorf("关闭窗口失败: %w", err)
	}
	if o.cfg.WindowExists != nil {
		deadline := time.Now().Add(o.cfg.StopWait)
		for time.Now().Before(deadline) {
			if !o.cfg.WindowExists(fg.ID) {
				return "已关闭窗口「" + title + "」", nil
			}
			time.Sleep(50 * time.Millisecond)
		}
		return "", fmt.Errorf("窗口「%s」没有响应关闭请求", title)
	}
	return "已关闭窗口「" + title + "」", nil
}

func (o *Ops) closeAppNow(app desktopEntry) (string, error) {
	if app.FlatpakID != "" {
		return o.closeFlatpakApp(app)
	}
	execPath := desktopExecPath(app.Exec)
	if execPath == "" {
		return "", fmt.Errorf("无法从 %s 的 Exec 解析出可执行文件", app.Name)
	}
	switch filepath.Base(execPath) {
	case "sh", "bash", "dash", "zsh":
		return "", fmt.Errorf("%s 通过 shell 启动,暂不支持按进程关闭", app.Name)
	}
	if o.isSelfExec(execPath) {
		return "", fmt.Errorf("不能关闭话痨自己")
	}
	pids := o.findPIDsByExec(execPath)
	if len(pids) == 0 {
		return app.Name + " 当前没有运行", nil
	}
	if err := o.stopPIDs(pids); err != nil {
		return "", fmt.Errorf("关闭 %s 失败: %w", app.Name, err)
	}
	return "已关闭 " + app.Name, nil
}

func (o *Ops) closeFlatpakApp(app desktopEntry) (string, error) {
	out, err := o.runCapture(5*time.Second, o.cfg.FlatpakBin, "ps", "--columns=application")
	if err != nil {
		return "", fmt.Errorf("查询 flatpak 运行状态失败: %w", err)
	}
	running := false
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == app.FlatpakID {
			running = true
			break
		}
	}
	if !running {
		return app.Name + " 当前没有运行", nil
	}
	if _, err := o.runCapture(5*time.Second, o.cfg.FlatpakBin, "kill", app.FlatpakID); err != nil {
		return "", fmt.Errorf("flatpak kill %s 失败: %w", app.FlatpakID, err)
	}
	return "已关闭 " + app.Name, nil
}

func desktopExecPath(execLine string) string {
	fields := splitExec(execLine)
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if f == "env" {
			continue
		}
		if strings.Contains(f, "=") && !strings.HasPrefix(f, "/") && i < len(fields)-1 {
			continue
		}
		if strings.HasPrefix(f, "%") {
			continue
		}
		if filepath.IsAbs(f) {
			return f
		}
		if p, err := exec.LookPath(f); err == nil {
			return p
		}
		return f
	}
	return ""
}

func (o *Ops) isSelfExec(execPath string) bool {
	self, err := os.Executable()
	if err != nil {
		return false
	}
	a, _ := filepath.EvalSymlinks(self)
	b, _ := filepath.EvalSymlinks(execPath)
	if a != "" && b != "" && a == b {
		return true
	}
	return filepath.Base(self) == filepath.Base(execPath)
}

// findPIDsByExec 在 /proc 里找以 execPath 启动的进程。
func (o *Ops) findPIDsByExec(execPath string) []int {
	target := execPath
	if resolved, err := filepath.EvalSymlinks(execPath); err == nil {
		target = resolved
	}
	base := filepath.Base(execPath)
	items, err := os.ReadDir(o.cfg.ProcDir)
	if err != nil {
		return nil
	}
	var pids []int
	for _, it := range items {
		pid, err := strconv.Atoi(it.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		pdir := filepath.Join(o.cfg.ProcDir, it.Name())
		cmdline, err := os.ReadFile(filepath.Join(pdir, "cmdline"))
		if err != nil || len(cmdline) == 0 {
			continue
		}
		argv := strings.Split(string(cmdline), "\x00")
		arg0 := argv[0]
		exe, _ := os.Readlink(filepath.Join(pdir, "exe"))
		matched := arg0 == execPath || (exe != "" && (exe == target || exe == execPath))
		if !matched && !strings.Contains(execPath, "/") {
			matched = arg0 == execPath || filepath.Base(exe) == base
		}
		if !matched {
			// AppImage 进程的 /proc/exe 在挂载点里,用 APPIMAGE 环境变量兜底
			matched = o.procEnvHas(pdir, "APPIMAGE="+execPath)
		}
		if matched {
			pids = append(pids, pid)
		}
	}
	sort.Ints(pids)
	return pids
}

func (o *Ops) procEnvHas(pdir, entry string) bool {
	b, err := os.ReadFile(filepath.Join(pdir, "environ"))
	if err != nil {
		return false
	}
	for _, kv := range strings.Split(string(b), "\x00") {
		if kv == entry {
			return true
		}
	}
	return false
}

// ---- Steam 游戏 ----

type game struct {
	ID      string
	Name    string
	Aliases []string
}

func (o *Ops) discoverGames() []game {
	byID := map[string]*game{}
	steamRoots := o.steamRoots()
	for _, root := range steamRoots {
		manifests, _ := filepath.Glob(filepath.Join(root, "steamapps", "appmanifest_*.acf"))
		for _, mf := range manifests {
			raw, err := os.ReadFile(mf)
			if err != nil {
				continue
			}
			id := acfField(raw, "appid")
			name := acfField(raw, "name")
			if id == "" || name == "" || isToolGame(name) {
				continue
			}
			g := byID[id]
			if g == nil {
				g = &game{ID: id, Name: name}
				byID[id] = g
			}
		}
	}
	// desktop 条目提供游戏别名(例如中文名)与显示名
	for _, e := range o.discoverDesktopEntries() {
		if e.GameID == "" {
			continue
		}
		g := byID[e.GameID]
		if g == nil {
			g = &game{ID: e.GameID}
			byID[e.GameID] = g
		}
		g.Aliases = dedupeStrings(append(g.Aliases, e.Aliases...))
		if e.Name != "" && (g.Name == "" || (e.Name != g.Name && hasHan(e.Name))) {
			// 优先用中文显示名，原英文名保留为别名
			old := g.Name
			g.Name = e.Name
			if old != "" {
				g.Aliases = dedupeStrings(append(g.Aliases, old))
			}
		}
	}
	out := make([]game, 0, len(byID))
	for _, g := range byID {
		if g.Name == "" {
			continue
		}
		g.Aliases = dedupeStrings(append([]string{g.Name}, g.Aliases...))
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name == out[j].Name {
			return out[i].ID < out[j].ID
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func isToolGame(name string) bool {
	lower := strings.ToLower(name)
	for _, pat := range []string{"steam linux runtime", "steamworks common redistributables", "proton"} {
		if strings.Contains(lower, pat) {
			return true
		}
	}
	return name == "FEX"
}

func acfField(raw []byte, key string) string {
	re := regexp.MustCompile(`"` + regexp.QuoteMeta(key) + `"\s+"([^"]*)"`)
	m := re.FindSubmatch(raw)
	if len(m) != 2 {
		return ""
	}
	return string(m[1])
}

func (o *Ops) steamRoots() []string {
	if o.cfg.SteamRoot != "" {
		return []string{o.cfg.SteamRoot}
	}
	candidates := []string{
		filepath.Join(o.cfg.Home, ".steam", "steam"),
		filepath.Join(o.cfg.Home, ".local", "share", "Steam"),
	}
	seen := map[string]bool{}
	var roots []string
	add := func(p string) {
		if p == "" || seen[p] {
			return
		}
		if st, err := os.Stat(filepath.Join(p, "steamapps")); err == nil && st.IsDir() {
			seen[p] = true
			roots = append(roots, p)
		}
	}
	for _, c := range candidates {
		add(c)
		if raw, err := os.ReadFile(filepath.Join(c, "steamapps", "libraryfolders.vdf")); err == nil {
			for _, m := range regexp.MustCompile(`"path"\s+"([^"]+)"`).FindAllStringSubmatch(string(raw), -1) {
				add(m[1])
			}
		}
	}
	return roots
}

func findGame(games []game, query string) (game, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return game{}, fmt.Errorf("缺少游戏名")
	}
	best := 0
	var matches []game
	for _, g := range games {
		score := matchName(q, g.Aliases)
		if score == 0 {
			score = matchName(q, []string{g.ID})
		}
		if score > best {
			best = score
			matches = []game{g}
		} else if score == best && score > 0 {
			matches = append(matches, g)
		}
	}
	if len(matches) == 0 {
		names := make([]string, 0, len(games))
		for _, g := range games {
			names = append(names, g.Name)
		}
		return game{}, fmt.Errorf("没有找到已安装的游戏「%s」;已安装游戏: %s", query, strings.Join(names, "、"))
	}
	if len(matches) > 1 {
		names := make([]string, 0, len(matches))
		for _, g := range matches {
			names = append(names, g.Name)
		}
		return game{}, fmt.Errorf("「%s」匹配到多个游戏: %s,请说清楚是哪一个", query, strings.Join(names, "、"))
	}
	return matches[0], nil
}

// OpenGame 通过 Steam 协议启动一个游戏。
func (o *Ops) OpenGame(name string) (string, error) {
	g, err := findGame(o.discoverGames(), name)
	if err != nil {
		return "", err
	}
	if pids := o.gamePIDs(g.ID); len(pids) > 0 {
		return "游戏「" + g.Name + "」已经在运行", nil
	}
	if err := o.startDetached(o.cfg.SteamBin, "steam://rungameid/"+g.ID); err != nil {
		return "", fmt.Errorf("启动游戏 %s 失败: %w", g.Name, err)
	}
	return "正在启动游戏「" + g.Name + "」", nil
}

func (o *Ops) closeGameNow(g game) (string, error) {
	pids := o.gamePIDs(g.ID)
	if len(pids) == 0 {
		return "游戏「" + g.Name + "」当前没有运行", nil
	}
	if err := o.stopPIDs(pids); err != nil {
		return "", fmt.Errorf("关闭游戏 %s 失败: %w", g.Name, err)
	}
	return "已关闭游戏「" + g.Name + "」", nil
}

func isGenericGameName(name string) bool {
	switch normName(name) {
	case "游戏", "当前游戏", "这个游戏", "当前运行的游戏", "正在运行的游戏", "运行中的游戏",
		"current game", "the game", "this game", "game":
		return true
	}
	return false
}

// RunningGames 返回当前正在运行的已安装游戏(按 SteamAppId/SteamGameId 环境变量匹配)。
func (o *Ops) RunningGames() []game {
	ids := o.runningAppIDs()
	if len(ids) == 0 {
		return nil
	}
	var out []game
	for _, g := range o.discoverGames() {
		if ids[g.ID] {
			out = append(out, g)
		}
	}
	return out
}

func (o *Ops) runningAppIDs() map[string]bool {
	ids := map[string]bool{}
	items, err := os.ReadDir(o.cfg.ProcDir)
	if err != nil {
		return ids
	}
	for _, it := range items {
		pid, err := strconv.Atoi(it.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(o.cfg.ProcDir, it.Name(), "environ"))
		if err != nil {
			continue
		}
		for _, kv := range strings.Split(string(b), "\x00") {
			switch {
			case strings.HasPrefix(kv, "SteamAppId="):
				if id := strings.TrimPrefix(kv, "SteamAppId="); id != "" {
					ids[id] = true
				}
			case strings.HasPrefix(kv, "SteamGameId="):
				if id := strings.TrimPrefix(kv, "SteamGameId="); id != "" {
					ids[id] = true
				}
			}
		}
	}
	return ids
}

// gamePIDs 找环境变量里带 SteamAppId/SteamGameId=<id> 的游戏进程。
func (o *Ops) gamePIDs(id string) []int {
	items, err := os.ReadDir(o.cfg.ProcDir)
	if err != nil {
		return nil
	}
	var pids []int
	for _, it := range items {
		pid, err := strconv.Atoi(it.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		pdir := filepath.Join(o.cfg.ProcDir, it.Name())
		if o.procEnvHas(pdir, "SteamAppId="+id) || o.procEnvHas(pdir, "SteamGameId="+id) {
			pids = append(pids, pid)
		}
	}
	sort.Ints(pids)
	return pids
}

// ---- Chrome / 网址 / 搜索 ----

func (o *Ops) findChrome() (desktopEntry, error) {
	apps := o.discoverApps()
	for _, a := range apps {
		if a.FlatpakID == "com.google.Chrome" || a.ID == "com.google.Chrome" {
			return a, nil
		}
	}
	for _, a := range apps {
		if matchName("chrome", a.Aliases) > 0 {
			return a, nil
		}
	}
	return desktopEntry{}, fmt.Errorf("没有找到 Chrome(需要先安装 Google Chrome)")
}

// OpenURL 在 Chrome 中打开 http/https 网址。
func (o *Ops) OpenURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", fmt.Errorf("缺少 url 参数")
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("只支持 http/https 网址,收到:%s", raw)
	}
	return o.openChromeURL(u.String(), "已在 Chrome 打开 "+u.String())
}

// SearchWeb 用默认搜索引擎在 Chrome 中搜索关键词。
func (o *Ops) SearchWeb(query string) (string, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return "", fmt.Errorf("缺少 query 参数")
	}
	u := o.cfg.SearchBase + url.QueryEscape(q)
	return o.openChromeURL(u, "已在 Chrome 搜索「"+q+"」")
}

func (o *Ops) openChromeURL(u, okMsg string) (string, error) {
	app, err := o.findChrome()
	if err != nil {
		return "", err
	}
	if err := o.startDetached(o.cfg.GioBin, "launch", app.Path, u); err != nil {
		return "", fmt.Errorf("在 Chrome 打开 %s 失败: %w", u, err)
	}
	return okMsg, nil
}

// ---- 进程与小工具 ----

func (o *Ops) stopPIDs(pids []int) error {
	for _, pid := range pids {
		err := o.cfg.Kill(pid, syscall.SIGTERM)
		if err != nil && !errors.Is(err, syscall.ESRCH) {
			return err
		}
	}
	if o.waitPIDsGone(pids, o.cfg.StopWait) {
		return nil
	}
	var alive []int
	for _, pid := range pids {
		if o.cfg.Alive(pid) {
			alive = append(alive, pid)
			if err := o.cfg.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
				return err
			}
		}
	}
	if len(alive) > 0 && !o.waitPIDsGone(alive, 500*time.Millisecond) {
		return fmt.Errorf("进程 %v 未能结束", alive)
	}
	return nil
}

func (o *Ops) waitPIDsGone(pids []int, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for {
		alive := false
		for _, pid := range pids {
			if o.cfg.Alive(pid) {
				alive = true
				break
			}
		}
		if !alive {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func (o *Ops) startDetached(bin string, args ...string) error {
	cmd := exec.Command(bin, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func (o *Ops) runCapture(timeout time.Duration, bin string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, args...).CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

func defaultDesktopDirs(home string) []string {
	var dirs []string
	if v := os.Getenv("XDG_DATA_HOME"); v != "" {
		dirs = append(dirs, filepath.Join(v, "applications"))
	} else {
		dirs = append(dirs, filepath.Join(home, ".local", "share", "applications"))
	}
	dirs = append(dirs, filepath.Join(home, ".local", "share", "flatpak", "exports", "share", "applications"))
	if v := os.Getenv("XDG_DATA_DIRS"); v != "" {
		for _, d := range filepath.SplitList(v) {
			dirs = append(dirs, filepath.Join(d, "applications"))
		}
	}
	dirs = append(dirs, "/var/lib/flatpak/exports/share/applications", "/usr/local/share/applications", "/usr/share/applications")
	return dedupeStrings(dirs)
}

func dedupeStrings(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func hasHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}
