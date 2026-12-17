// Package steamui 通过 Steam 客户端的 Chrome DevTools Protocol(CDP)控制
// SteamVR 原生界面(Steam GamepadUI 的 dashboard / 库 / 快捷栏 / 菜单 / 键盘等
// overlay 页面)。
//
// SteamOS 上 steamwebhelper 启动时带 --remote-debugging-port(默认 8080),每个
// SteamVR overlay 页面都是独立的 CDP page target,URL 带 vrOverlayKey=...。
package steamui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

const (
	defaultEndpoint = "http://127.0.0.1:8080"
	overlayPrefix   = "valve.steam.gamepadui"
)

var (
	// ErrNotFound 表示 CDP 页面都在,但没有匹配目标文字的可点击元素。
	ErrNotFound = errors.New("SteamVR 界面没有找到匹配的元素")
	// ErrNoTargets 表示没有发现 SteamVR GamepadUI 的 CDP 页面。
	ErrNoTargets = errors.New("没有发现 SteamVR GamepadUI 页面")
)

var debugSteamUI = os.Getenv("STEAMUI_DEBUG") != ""

// Config 是 CDP 客户端配置(零值使用自动发现的 Steam 客户端调试端口)。
type Config struct {
	Endpoint string // 例如 http://127.0.0.1:8080;空 = 自动发现
	Timeout  time.Duration
	HTTP     *http.Client

	ProcDir string // 测试注入点;默认 /proc
}

// Target 是一个 SteamVR GamepadUI 的 CDP 页面。
type Target struct {
	Title        string
	URL          string
	OverlayKey   string
	WebSocketURL string
}

// Result 是一次成功点击的结果。
type Result struct {
	Label      string // 被点击元素识别到的文字
	OverlayKey string
	PageTitle  string
	Visible    bool
	Score      int
}

// Client 是 SteamVR GamepadUI CDP 客户端。
type Client struct {
	cfg Config
}

// New 创建客户端。
func New(cfg Config) *Client {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 8 * time.Second
	}
	if cfg.ProcDir == "" {
		cfg.ProcDir = "/proc"
	}
	if cfg.HTTP == nil {
		cfg.HTTP = &http.Client{Timeout: cfg.Timeout}
	}
	return &Client{cfg: cfg}
}

func (c *Client) endpoint() string {
	if c.cfg.Endpoint != "" {
		return strings.TrimRight(c.cfg.Endpoint, "/")
	}
	if v := os.Getenv("CHATTERBOX_STEAM_CDP"); v != "" {
		return strings.TrimRight(v, "/")
	}
	if ep := discoverEndpoint(c.cfg.ProcDir); ep != "" {
		return ep
	}
	return defaultEndpoint
}

// discoverEndpoint 从 steamwebhelper 的 cmdline 里找 --remote-debugging-port。
func discoverEndpoint(procDir string) string {
	entries, err := os.ReadDir(procDir)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		b, err := os.ReadFile(filepath.Join(procDir, e.Name(), "cmdline"))
		if err != nil {
			continue
		}
		cmd := string(b)
		if !strings.Contains(cmd, "steamwebhelper") {
			continue
		}
		for _, arg := range strings.Split(cmd, "\x00") {
			if !strings.HasPrefix(arg, "--remote-debugging-port=") {
				continue
			}
			port := strings.TrimPrefix(arg, "--remote-debugging-port=")
			if _, err := strconv.Atoi(port); err == nil {
				return "http://127.0.0.1:" + port
			}
		}
	}
	return ""
}

// Targets 列出 SteamVR GamepadUI 的 CDP 页面。
func (c *Client) Targets(ctx context.Context) ([]Target, error) {
	ep := c.endpoint()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ep+"/json/list", nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.cfg.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("连接 Steam 客户端 CDP(%s): %w", ep, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("读取 CDP 页面列表: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("CDP /json/list 返回 HTTP %d", resp.StatusCode)
	}
	var list []struct {
		Title        string `json:"title"`
		URL          string `json:"url"`
		WebSocketURL string `json:"webSocketDebuggerUrl"`
		Type         string `json:"type"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("解析 CDP 页面列表: %w", err)
	}
	var out []Target
	for _, it := range list {
		if it.Type != "page" || it.WebSocketURL == "" {
			continue
		}
		key := overlayKey(it.URL)
		if !strings.HasPrefix(key, overlayPrefix) {
			continue
		}
		out = append(out, Target{
			Title:        it.Title,
			URL:          it.URL,
			OverlayKey:   key,
			WebSocketURL: it.WebSocketURL,
		})
	}
	return out, nil
}

func overlayKey(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return u.Query().Get("vrOverlayKey")
}

// Eval 在指定 overlayKey 的页面执行 JS 表达式并返回结果(调试/状态查询用)。
func (c *Client) Eval(ctx context.Context, overlayKey, expr string) (string, error) {
	targets, err := c.Targets(ctx)
	if err != nil {
		return "", err
	}
	for _, t := range targets {
		if t.OverlayKey == overlayKey {
			return c.eval(ctx, t.WebSocketURL, expr)
		}
	}
	return "", fmt.Errorf("没有找到 overlay %q", overlayKey)
}

// Click 在所有 SteamVR GamepadUI 页面里查找与 target 匹配的可点击元素并点击。
func (c *Client) Click(ctx context.Context, target string) (Result, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return Result{}, fmt.Errorf("缺少点击目标")
	}
	targets, err := c.Targets(ctx)
	if err != nil {
		return Result{}, err
	}
	if len(targets) == 0 {
		return Result{}, ErrNoTargets
	}

	type candidate struct {
		target Target
		find   findResult
		score  int
	}
	var (
		best    *candidate
		lastErr error
		okPages int
	)
	for _, t := range targets {
		raw, err := c.eval(ctx, t.WebSocketURL, findExpr(target))
		if err != nil {
			lastErr = err
			if debugSteamUI {
				fmt.Fprintf(os.Stderr, "steamui: eval %s: %v\n", t.OverlayKey, err)
			}
			continue
		}
		okPages++
		var fr findResult
		if err := json.Unmarshal([]byte(raw), &fr); err != nil {
			lastErr = err
			continue
		}
		if debugSteamUI {
			fmt.Fprintf(os.Stderr, "steamui: %s -> %s\n", t.OverlayKey, raw)
		}
		if !fr.Found {
			continue
		}
		score := fr.Score
		if fr.Visible {
			score += 200
		}
		if t.OverlayKey == "valve.steam.gamepadui.main" {
			score += 10
		}
		if best == nil || score > best.score {
			best = &candidate{target: t, find: fr, score: score}
		}
	}
	if okPages == 0 && lastErr != nil {
		return Result{}, fmt.Errorf("CDP 连接失败: %w", lastErr)
	}
	if best == nil {
		return Result{}, ErrNotFound
	}

	raw, err := c.eval(ctx, best.target.WebSocketURL, clickExpr(target))
	if err != nil {
		return Result{}, fmt.Errorf("CDP 点击失败: %w", err)
	}
	if debugSteamUI {
		fmt.Fprintf(os.Stderr, "steamui: click %s -> %s\n", best.target.OverlayKey, raw)
	}
	var cr findResult
	if err := json.Unmarshal([]byte(raw), &cr); err != nil {
		return Result{}, fmt.Errorf("解析点击结果: %w", err)
	}
	if !cr.Found || !cr.Clicked {
		return Result{}, ErrNotFound
	}
	label := strings.TrimSpace(cr.Label)
	if label == "" {
		label = strings.TrimSpace(best.find.Label)
	}
	if label == "" {
		label = target
	}
	return Result{
		Label:      label,
		OverlayKey: best.target.OverlayKey,
		PageTitle:  best.target.Title,
		Visible:    best.find.Visible,
		Score:      best.score,
	}, nil
}

type findResult struct {
	Found   bool      `json:"found"`
	Clicked bool      `json:"clicked"`
	Score   int       `json:"score"`
	Label   string    `json:"label"`
	Visible bool      `json:"visible"`
	Tag     string    `json:"tag"`
	Role    string    `json:"role"`
	Rect    []float64 `json:"rect"`
}

type cdpResponse struct {
	ID     int             `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func (c *Client) eval(ctx context.Context, wsURL, expr string) (string, error) {
	dialer := websocket.Dialer{
		HandshakeTimeout: c.cfg.Timeout,
		Proxy:            nil,
	}
	conn, resp, err := dialer.DialContext(ctx, wsURL, nil)
	if err != nil {
		if resp != nil && resp.Body != nil {
			resp.Body.Close()
		}
		return "", err
	}
	defer conn.Close()
	deadline := time.Now().Add(c.cfg.Timeout)
	_ = conn.SetReadDeadline(deadline)
	_ = conn.SetWriteDeadline(deadline)
	req := map[string]any{
		"id":     1,
		"method": "Runtime.evaluate",
		"params": map[string]any{
			"expression":    expr,
			"returnByValue": true,
			"awaitPromise":  true,
		},
	}
	if err := conn.WriteJSON(req); err != nil {
		return "", err
	}
	for {
		var msg cdpResponse
		if err := conn.ReadJSON(&msg); err != nil {
			return "", err
		}
		if msg.ID != 1 {
			continue
		}
		if msg.Error != nil {
			return "", fmt.Errorf("CDP: %s", msg.Error.Message)
		}
		var rr struct {
			Result struct {
				Type        string `json:"type"`
				Value       any    `json:"value"`
				Description string `json:"description"`
			} `json:"result"`
			ExceptionDetails *struct {
				Text string `json:"text"`
			} `json:"exceptionDetails"`
		}
		if err := json.Unmarshal(msg.Result, &rr); err != nil {
			return "", err
		}
		if rr.ExceptionDetails != nil {
			return "", fmt.Errorf("JS 异常: %s", rr.ExceptionDetails.Text)
		}
		if s, ok := rr.Result.Value.(string); ok {
			return s, nil
		}
		b, _ := json.Marshal(rr.Result.Value)
		return string(b), nil
	}
}

func quoteJS(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// findScriptBody 是查找点击元素的 JS(返回 best 对象或 null);调用方包一层函数。
const findScriptBody = `
		const q = TARGET_JSON;
		const norm = function(s) { return String(s || "").replace(/\s+/g, " ").trim().toLowerCase(); };
		const firstLine = function(s) {
			const lines = String(s || "").split(/\r?\n/).map(function(x) { return x.trim(); }).filter(Boolean);
			return lines.length ? lines[0] : "";
		};
		const qn = norm(q);
		if (!qn) return null;
		const sel = 'button,a,[role="button"],[role="tab"],[role="link"],[role="menuitem"],[role="option"],[role="checkbox"],[role="radio"],[role="switch"],[tabindex],[onclick]';
		const nodes = document.querySelectorAll(sel);
		let best = null;
		const seen = new Set();
		for (const el of nodes) {
			if (seen.has(el)) continue;
			seen.add(el);
			const st = window.getComputedStyle(el);
			if (st.display === "none" || st.visibility === "hidden") continue;
			const rect = el.getBoundingClientRect();
			if (rect.width <= 0 || rect.height <= 0) continue;
			const rawLabel = String(el.getAttribute("aria-label") || el.getAttribute("title") || firstLine(el.innerText) || firstLine(el.textContent) || "").replace(/\s+/g, " ").trim();
			const labels = [el.innerText, el.textContent, el.getAttribute("aria-label"), el.getAttribute("title")].filter(Boolean).map(norm);
			let score = 0;
			for (const lab of labels) {
				if (!lab) continue;
				if (lab === qn) score = Math.max(score, 100);
				else if (lab.indexOf(qn) >= 0) score = Math.max(score, 60 + Math.min(20, qn.length));
				else if (lab.length >= 2 && qn.indexOf(lab) >= 0) score = Math.max(50 + Math.min(10, lab.length), score);
			}
			if (!score) continue;
			const inView = rect.right > 0 && rect.bottom > 0 && rect.left < window.innerWidth && rect.top < window.innerHeight;
			if (inView) score += 40;
			if (rawLabel.length <= 120) score += 15;
			if (!best || score > best.score) best = {el: el, score: score, rect: rect, rawLabel: rawLabel};
		}
`

func findExpr(target string) string {
	body := strings.Replace(findScriptBody, "TARGET_JSON", quoteJS(target), 1)
	return `(function(){` + body + `
		if (!best) return JSON.stringify({found:false, visible: document.visibilityState === "visible"});
		return JSON.stringify({
			found: true, score: best.score, label: best.rawLabel.slice(0, 160),
			tag: best.el.tagName, role: best.el.getAttribute("role") || "",
			visible: document.visibilityState === "visible",
			rect: [best.rect.x, best.rect.y, best.rect.width, best.rect.height]
		});
	})()`
}

func clickExpr(target string) string {
	body := strings.Replace(findScriptBody, "TARGET_JSON", quoteJS(target), 1)
	return `(function(){` + body + `
		if (!best) return JSON.stringify({found:false, clicked:false, visible: document.visibilityState === "visible"});
		const el = best.el;
		try { el.scrollIntoView({block: "center", inline: "center"}); } catch (e) {}
		const r = el.getBoundingClientRect();
		const x = r.left + r.width / 2;
		const y = r.top + r.height / 2;
		try { el.focus({preventScroll: true}); } catch (e) {}
		const mkOpts = function(extra) {
			const o = {bubbles: true, cancelable: true, view: window, clientX: x, clientY: y, button: 0, buttons: 1};
			if (extra) for (const k in extra) o[k] = extra[k];
			return o;
		};
		const fire = function(type) {
			let ev;
			if (type.indexOf("pointer") === 0 && typeof PointerEvent !== "undefined") {
				ev = new PointerEvent(type, mkOpts({pointerId: 1, pointerType: "mouse", isPrimary: true}));
			} else {
				ev = new MouseEvent(type, mkOpts(null));
			}
			el.dispatchEvent(ev);
		};
		fire("pointerdown"); fire("mousedown");
		fire("pointerup"); fire("mouseup");
		el.click();
		return JSON.stringify({
			found: true, clicked: true, score: best.score, label: best.rawLabel.slice(0, 160),
			visible: document.visibilityState === "visible"
		});
	})()`
}
