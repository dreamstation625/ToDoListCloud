package search

import "testing"

func TestTokensChineseBigrams(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"发布", []string{"发布"}},
		{"发布会", []string{"发布", "布会"}},
		{"整理第三季度发布说明", []string{"整理", "理第", "第三", "三季", "季度", "度发", "发布", "布说", "说明"}},
		{"单", []string{"单"}},
	}
	for _, c := range cases {
		got := Tokens(c.in)
		if len(got) != len(c.want) {
			t.Errorf("%q 切出 %d 个 token %v，期望 %d 个 %v", c.in, len(got), got, len(c.want), c.want)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("%q 第 %d 个 token 为 %q，期望 %q", c.in, i, got[i], c.want[i])
			}
		}
	}
}

func TestTokensAsciiWordsKeptWhole(t *testing.T) {
	got := Tokens("Q3 Release NOTES 2026")
	want := []string{"q3", "release", "notes", "2026"}
	if len(got) != len(want) {
		t.Fatalf("得到 %v，期望 %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("第 %d 个 token 为 %q，期望 %q", i, got[i], want[i])
		}
	}
}

func TestTokensMixedAndPunctuation(t *testing.T) {
	// 中英混排时中文二元组不应跨过 ASCII 段。
	got := Tokens("发布v2.0说明")
	want := []string{"发布", "v2", "0", "说明"}
	if len(got) != len(want) {
		t.Fatalf("得到 %v，期望 %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("第 %d 个 token 为 %q，期望 %q", i, got[i], want[i])
		}
	}
}

func TestTokensEmpty(t *testing.T) {
	for _, in := range []string{"", "   ", "!!!", "。，、"} {
		if got := Tokens(in); len(got) != 0 {
			t.Errorf("%q 应切不出 token，得到 %v", in, got)
		}
	}
}

func TestMatchQueryRequiresAdjacency(t *testing.T) {
	q := MatchQuery("材料准备")
	want := `"材料 料准 准备"`
	if q != want {
		t.Errorf("得到 %s，期望 %s", q, want)
	}

	if got := MatchQuery(""); got != "" {
		t.Errorf("空关键词应返回空串，得到 %q", got)
	}
	if got := MatchQuery("！？"); got != "" {
		t.Errorf("纯标点应返回空串，得到 %q", got)
	}
}

func TestMatchQueryEscapesQuotes(t *testing.T) {
	// 关键词里的双引号不能直接进 MATCH，否则破坏短语语法。
	got := MatchQuery(`ab"cd`)
	if got == "" {
		t.Fatal("应生成查询")
	}
	if want := `"ab cd"`; got != want {
		t.Errorf("得到 %s，期望 %s", got, want)
	}
}

func TestIndexConcatenatesParts(t *testing.T) {
	got := Index("发布", "notes")
	want := "发布 notes"
	if got != want {
		t.Errorf("得到 %q，期望 %q", got, want)
	}
}
