//go:build linux && (amd64 || arm64)

package app

import "strings"

// splitSentences 把回复文本切成适合逐句 TTS 合成的片段:
// 按句末标点(。!?;… 等)和换行切;从句在逗号/顿号处切开(当前段已够长时),
// 让第一段尽快合成出声,后面的句子边播边合成。
func splitSentences(text string) []string {
	const (
		commaMin = 8  // 至少这么多个字符才在逗号处切(避免把"好的,"这种切碎)
		maxRunes = 48 // 无标点长句的兜底切分阈值(2× 强制切)
	)

	var (
		out []string
		cur []rune
	)
	flush := func() {
		if s := strings.TrimSpace(string(cur)); s != "" {
			out = append(out, s)
		}
		cur = cur[:0]
	}
	rs := []rune(text)
	for i, r := range rs {
		cur = append(cur, r)
		switch r {
		case '。', '！', '？', '；', '!', '?', ';', '…', '\n':
			flush()
		case '.':
			// 英文句点:后面是空白/结尾才算句末(避免 3.14)
			if i+1 >= len(rs) || rs[i+1] == ' ' || rs[i+1] == '\n' || rs[i+1] == '\t' {
				flush()
			}
		case '，', ',', '、':
			if len(cur) >= commaMin {
				flush()
			}
		}
		if len(cur) >= maxRunes*2 {
			flush() // 兜底:超长无标点
		}
	}
	flush()
	return out
}
