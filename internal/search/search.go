// Package search 把文本转成全文索引的 token，并构造查询短语。
//
// SQLite 自带的 unicode61 分词器按空白和标点切分，中文整句会变成一个 token，
// 只能前缀匹配到句首。这里改成字符二元组：中文相邻两字切一个 token，
// ASCII 连续的字母数字整词保留。查询时把关键词同样切分后用短语查询，
// 要求 token 相邻且有序，等价于子串匹配，且不依赖任何外部分词库。
package search

import (
	"strings"
	"unicode"
)

// Tokens 把一段文本切成索引 token。
//
// 规则：
//   - ASCII 字母数字按连续段保留为一个小写 token；
//   - 其他语种的字母与数字（含中文、日文、韩文）按相邻两字切分，
//     落单的一字保留自身，避免单字查询完全失配；
//   - 标点、符号与空白作为分隔符。判断依据是 Unicode 类别，
//     而不是「大于 127」，否则中文标点会被当成汉字切进索引。
func Tokens(s string) []string {
	var out []string
	var ascii, runes []rune

	flushASCII := func() {
		if len(ascii) > 0 {
			out = append(out, string(ascii))
			ascii = ascii[:0]
		}
	}
	flushRunes := func() {
		if len(runes) == 1 {
			out = append(out, string(runes))
		}
		for i := 0; i+1 < len(runes); i++ {
			out = append(out, string(runes[i:i+2]))
		}
		runes = runes[:0]
	}

	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			flushRunes()
			ascii = append(ascii, r)
		case r > 127 && (unicode.IsLetter(r) || unicode.IsDigit(r)):
			flushASCII()
			runes = append(runes, r)
		default:
			flushASCII()
			flushRunes()
		}
	}
	flushASCII()
	flushRunes()
	return out
}

// Index 生成写入索引列的文本，token 之间用空格分隔。
func Index(parts ...string) string {
	var all []string
	for _, p := range parts {
		all = append(all, Tokens(p)...)
	}
	return strings.Join(all, " ")
}

// MatchQuery 把用户输入转成 FTS5 MATCH 表达式。
//
// 返回空串表示关键词切不出任何 token，调用方应直接返回空结果，
// 而不是把空串塞进 MATCH（那会触发语法错误）。
func MatchQuery(q string) string {
	tokens := Tokens(q)
	if len(tokens) == 0 {
		return ""
	}

	// 单个汉字查询走前缀匹配。索引里存的是二元组，单字「旧」本身不入库，
	// 只有「旧的」；用前缀查询才符合「搜一个字也能找到」的直觉。
	if len(tokens) == 1 && len([]rune(tokens[0])) == 1 {
		return `"` + strings.ReplaceAll(tokens[0], `"`, `""`) + `"*`
	}

	// 其余情况用引号包裹成短语，要求 token 相邻且有序，
	// 避免「材料准备」命中「准备材料」。
	indexed := strings.Join(tokens, " ")
	return `"` + strings.ReplaceAll(indexed, `"`, `""`) + `"`
}
