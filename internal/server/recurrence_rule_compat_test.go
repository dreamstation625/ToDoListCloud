package server_test

import (
	"net/http"
	"strings"
	"testing"
)

// 这个文件钉住 `rule` 字段的向后兼容：对象与「对象的 JSON 字符串」两种
// 写法都必须能创建出同样的系列。
//
// 为什么这条测试必须存在：为了修「请求要字符串、响应是对象」这个不对称，
// 我让 `rule` 两种都收。改动本身很小，但它动的是阶段 4 就已经在用的
// 请求约定——仓库里的 scripts/verify-stage4.sh 一直是先 json.dumps 再
// 把字符串嵌进请求体的。如果只顾着让对象形式通过，把字符串形式弄坏了，
// 阶段 4 的验收脚本会在下一次全量复测时才红，而那时离这次改动已经很远。
//
// 反过来，如果只留字符串形式，那「读出来改一个字段再写回去」这条最自然的
// 用法就得让调用方先 stringify 一次——而文档里写的却是对象，照文档写必错。

// TestSeriesRuleAcceptsObjectAndString 验证两种写法都能被接受。
//
// 注意两条系列要挂在**不同模板**上：`uq_occurrence_resource` 让一个资源
// 只能属于一条发生记录，所以同一个模板挂第二条系列会被拒。这不是本测试
// 要验的东西（那条见 TestSeriesRejectsDuplicateTemplate），但忘掉它会让
// 这条测试以 400/500 失败，看起来像「字符串形态不被支持」。
func TestSeriesRuleAcceptsObjectAndString(t *testing.T) {
	ls := newLiveServer(t)
	objTask := ls.createTask(t, "对象写法的模板")
	strTask := ls.createTask(t, "字符串写法的模板")

	const anchor = "2026-11-30"

	// 对象形态：照文档写。
	objResp, objRaw := ls.do(t, http.MethodPost, "/api/v1/recurrence-series", map[string]any{
		"resourceType": "task",
		"resourceId":   objTask,
		"rule": map[string]any{
			"kind":     "weekly",
			"weekdays": []int{1, 3, 5},
		},
		"timeZone": "Asia/Shanghai",
		"anchorAt": anchor,
		"allDay":   true,
	})
	if objResp.StatusCode != http.StatusCreated {
		t.Fatalf("对象形态被拒 %d：%s", objResp.StatusCode, objRaw)
	}

	// 字符串形态：阶段 4 脚本与老客户端用的写法。
	strResp, strRaw := ls.do(t, http.MethodPost, "/api/v1/recurrence-series", map[string]any{
		"resourceType": "task",
		"resourceId":   strTask,
		"rule":         `{"kind":"weekly","weekdays":[1,3,5]}`,
		"timeZone":     "Asia/Shanghai",
		"anchorAt":     anchor,
		"allDay":       true,
	})
	if strResp.StatusCode != http.StatusCreated {
		t.Fatalf("字符串形态被拒 %d：%s（老客户端会在这里挂掉）",
			strResp.StatusCode, strRaw)
	}

	// 空规则仍然要被拒：两种都收不等于什么都收。
	// 这条防的是「放得太宽」——如果 UnmarshalJSON 把无法识别的内容
	// 静默当成空字符串，那 rule 就成了可选字段，而缺规则的系列毫无意义。
	badResp, badRaw := ls.do(t, http.MethodPost, "/api/v1/recurrence-series", map[string]any{
		"resourceType": "task",
		"resourceId":   objTask,
		"rule":         12345,
		"timeZone":     "Asia/Shanghai",
		"anchorAt":     anchor,
	})
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("非对象非字符串的 rule 应被拒为 400，实际 %d：%s",
			badResp.StatusCode, badRaw)
	}
}

// TestSeriesRejectsDuplicateTemplate 钉住「一个模板只能挂一条系列」的
// 错误形态：必须是 400 且带可读原因，**不能是 500**。
//
// 这条是补示例时顺手发现的真实缺陷：原先没有显式校验，第二次创建会撞
// `uq_occurrence_resource`，错误一路冒到 HTTP 层变成
// `internal.unexpected`「服务内部错误」。调用方看到服务器 500，会去查
// 服务端日志，而真实原因只是他把同一个模板用了两次——猜不到。
func TestSeriesRejectsDuplicateTemplate(t *testing.T) {
	ls := newLiveServer(t)
	taskID := ls.createTask(t, "会被挂两次系列的任务")

	body := map[string]any{
		"resourceType": "task",
		"resourceId":   taskID,
		"rule":         map[string]any{"kind": "daily"},
		"timeZone":     "Asia/Shanghai",
		"anchorAt":     "2026-11-30",
		"allDay":       true,
	}

	if resp, raw := ls.do(t, http.MethodPost, "/api/v1/recurrence-series", body); resp.StatusCode != http.StatusCreated {
		t.Fatalf("第一次创建失败 %d：%s", resp.StatusCode, raw)
	}

	resp, raw := ls.do(t, http.MethodPost, "/api/v1/recurrence-series", body)
	if resp.StatusCode == http.StatusInternalServerError {
		t.Fatalf("重复模板导致 500：唯一约束没被翻译成可读错误：%s", raw)
	}
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("重复模板应返回 400，实际 %d：%s", resp.StatusCode, raw)
	}
	if !strings.Contains(string(raw), "只能有一条") {
		t.Fatalf("错误信息没说清原因：%s", raw)
	}
}

// TestSeriesPreviewAcceptsObjectRule 覆盖 preview 端点：它与创建端点
// 走的是两段独立的解码代码，一处改了另一处忘了改的话，前端预览会先坏
// 而创建还能用——这种半坏的状态最难定位。
func TestSeriesPreviewAcceptsObjectRule(t *testing.T) {
	ls := newLiveServer(t)

	resp, raw := ls.do(t, http.MethodPost, "/api/v1/recurrence-series/preview", map[string]any{
		"rule":     map[string]any{"kind": "weekly", "weekdays": []int{1, 3, 5}},
		"timeZone": "Asia/Shanghai",
		"anchorAt": "2026-11-30",
		"allDay":   true,
		"from":     "2026-11-30",
		"to":       "2026-12-13",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("preview 对象形态被拒 %d：%s", resp.StatusCode, raw)
	}
}
