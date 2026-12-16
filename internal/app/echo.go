//go:build linux && (amd64 || arm64)

package app

import (
	"strings"
	"unicode"
)

// normEcho 去掉空白、标点与符号,用于“是否复述”的比较。
func normEcho(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) {
			continue
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

// filterEcho 检测并去掉回复开头复述的用户原话(Qwen3-Omni 偶发退化:
// 把用户的话原样吐回来,有时是“原话+回答”)。
// 返回清理后的文本与是否检测到复读;纯复读(去掉后没有有效内容)返回 ("", true)。
func filterEcho(heard, reply string) (string, bool) {
	nh := normEcho(heard)
	if nh == "" {
		return reply, false
	}
	nr := normEcho(reply)
	if nr == nh {
		return "", true // 整条就是复读
	}
	want := []rune(nh)
	// “原话+回答”:原话至少 3 个字且是回复的前缀
	if len(want) < 3 || !strings.HasPrefix(nr, nh) {
		return reply, false
	}
	matched := 0
	cut := len(reply)
	for i, r := range reply {
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) {
			continue
		}
		if matched < len(want) && unicode.ToLower(r) == want[matched] {
			matched++
			if matched == len(want) {
				cut = i + len(string(r))
				break
			}
			continue
		}
		return reply, false // 中途对不上,不算前缀复述
	}
	if matched < len(want) {
		return reply, false
	}
	rest := strings.TrimLeftFunc(reply[cut:], func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r)
	})
	rest = strings.TrimSpace(rest)
	if len([]rune(normEcho(rest))) < 2 {
		return "", true // 去掉原话后没剩什么,算纯复读
	}
	return rest, true
}

// isASRPromptEcho 判断 ASR 结果是不是把提示词本身复读了。
func isASRPromptEcho(heard string) bool {
	n := normEcho(heard)
	if n == "" {
		return false
	}
	return strings.Contains(n, "只转写") || strings.Contains(n, "不要解释") || strings.Contains(n, "不要回答")
}
