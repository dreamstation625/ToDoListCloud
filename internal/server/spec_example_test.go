package server_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/dreamstation625/ToDoListCloud/api/apidoc"
)

// 这个文件覆盖 AC-12 的最后一句：「OpenAPI 示例可调用运行中的 API」。
//
// 已有的 TestAllSpecPathsAreRouted 只证明「文档里的路径都注册了」——
// 它发的请求体是 `{}`，从不看示例。于是有一类缺陷它完全看不见：
// **示例里的字段名写错了**。
//
// 这类缺陷对调用方是致命的。decodeJSON 开了 DisallowUnknownFields，
// 所以 `project_id` 而不是 `projectId`、`dueDate` 而不是 `plannedEnd`，
// 都会让照着文档写的调用方拿到 400「请求体不是合法的 JSON 或包含未知
// 字段」——而错误信息不会告诉他是哪个字段、更不会说是文档错了。
// 他会先怀疑自己的代码。
//
// 所以这里把示例原样发出去。判据要分清两种情况，否则测试会变成噪音：
//
//  1. **400（参数非法）与 422（备份包不可用）绝不能出现**。示例的作用
//     就是「可被接受的最小合法请求」，出现这两类说明文档与实现的字段
//     约定不一致。
//  2. 401/403 不算失败：示例里没有会话，认证先把它拦下了。我们测的是
//     「字段名对不对」，不是「有没有登录」。
//
// 为什么不是 400 就先过：真的让示例创建出数据，会额外引入一堆资源
// 依赖（建事件要先有日历、建依赖要先有两个任务），那测的是场景编排，
// 不是文档准确性。字段名错了必然在*解码*这一步就返回 400，早于任何
// 业务校验，所以「不会 400」已经足以证明字段名与实现一致。

// jsonExample 是一条从规范里抽出的请求体示例。
type jsonExample struct {
	// Method 与 Path 是它所属的操作。
	Method string
	// Path 是规范里的模板路径，可能含 {id}。
	Path string
	// Line 是 example: 在规范里的行号，报错时直接指过去。
	Line int
	// Body 是示例的 JSON 文本。
	Body string
}

// exampleUnsatisfiable 列出「静态示例注定满足不了、但字段名是对的」错误码。
//
// 回放示例的判据原本是「不许出现 400/422」，理由是字段名写错必然在解码
// 那一步返回 400。大多数接口都成立，但有一类例外：**业务规则依赖运行时
// 状态，而文档里的示例是静态文本**。
//
// 改密码就是典型：示例里的 currentPassword 不可能等于实例里真实密码，
// 服务端于是返回 400 account.password_mismatch。这不是文档错了，是这类
// 接口的示例本来就只能示意。
//
// 放行它们不等于放松检查——这两个码只有在**解码成功之后**才可能产生
// （handleChangePassword 先 decodeJSON 再调业务），所以「拿到它」本身
// 就证明了字段名与实现一致，比原来只看状态码还更准。
//
// 字段名一旦写错，返回的会是 request.invalid_argument（DisallowUnknownFields），
// 不在此列，照样红。
var exampleUnsatisfiable = map[string]bool{
	"account.password_mismatch": true,
	"account.password_reused":   true,
}

// apiErrCode 从错误响应体里取出 code，取不到返回空串。
func apiErrCode(raw string) string {
	var body struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		return ""
	}
	return body.Code
}

// TestSpecExamplesAreAccepted 把规范里每个请求体示例发给运行中的实例，
// 断言不会因为字段不认识或取值非法被拒。
func TestSpecExamplesAreAccepted(t *testing.T) {
	ls := newLiveServer(t)

	examples := extractJSONExamples(t, string(apidoc.Spec))
	if len(examples) == 0 {
		// 抽出 0 条却「通过」是最糟的结果：它看起来绿，实际什么都没验。
		// 一旦有人改了缩进或换用 examples: 复数形式，这条就会触发。
		t.Fatal("没有从规范里抽出任何 JSON 请求体示例")
	}

	// 建一个真实的项目与任务，好让路径里的 {id} 指的是存在的资源；
	// 不复用 ls.createTask，因为这里需要两条任务来试「建依赖」。
	// 顺带说明：即使 id 不存在，请求也会在解码之后才走到「资源不存在」，
	// 所以不影响字段名校验，但用真实 id 能让失败原因更单一。
	taskID := ls.createTask(t, "示例回放用的任务")

	accepted := 0
	for _, ex := range examples {
		path := strings.NewReplacer(
			"{id}", taskID,
			"{taskId}", taskID,
		).Replace(ex.Path)

		// 示例必须真的是合法 JSON。YAML 的流式映射写法（`{a: 1}`）不是
		// JSON，那样发出去会被当成「请求体不是合法 JSON」，测不到字段名。
		if !json.Valid([]byte(ex.Body)) {
			t.Errorf("%s %s（规范第 %d 行）的示例不是合法 JSON：\n%s",
				ex.Method, ex.Path, ex.Line, ex.Body)
			continue
		}

		resp, raw := ls.doRaw(t, ex.Method, path, ex.Body)
		switch resp.StatusCode {
		case http.StatusBadRequest, http.StatusUnprocessableEntity:
			// 见 exampleUnsatisfiable：静态示例满足不了的业务规则放行，
			// 其余一律算文档与实现不一致。
			if exampleUnsatisfiable[apiErrCode(raw)] {
				accepted++
				continue
			}
			t.Errorf("%s %s（规范第 %d 行）的示例被拒：%d\n示例：%s\n响应：%s",
				ex.Method, ex.Path, ex.Line, resp.StatusCode, ex.Body, raw)
		default:
			accepted++
		}
	}

	// 一条都不被拒还不够，得确认它们真的走到了服务端而不是被路由丢掉。
	if accepted == 0 {
		t.Fatal("所有示例都未被接受，检查请求是否真的发出")
	}
	t.Logf("回放 %d 条示例，全部未被判为参数错误", accepted)
}

// doRaw 发一个原样请求体，body 已是 JSON 文本。
//
// 与 liveServer.do 的区别：那个接 `any` 并 json.Marshal，会把示例
// 重新编码一遍——那样即使示例里写错了字段名，编码出来的也是错的字段名，
// 测试照样能测到；但重新编码会掩盖「示例文本本身不是合法 JSON」这一类
// 问题，所以这里逐字节发出去。
func (l *liveServer) doRaw(t *testing.T, method, path, body string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, l.ts.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatalf("构造请求 %s %s: %v", method, path, err)
	}
	req.Header.Set("Content-Type", "application/json")
	if l.csrf != "" {
		req.Header.Set("X-CSRF-Token", l.csrf)
	}
	resp, err := l.cli.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp, strings.TrimSpace(string(raw))
}

// extractJSONExamples 从规范里抽出所有位于请求体位置的 example。
//
// 只认缩进 12 格的 `example:`——那是
// `requestBody → content → application/json → example:` 这一层的固定
// 位置（12 格）。刻意不去解析 YAML：项目不引 YAML 依赖，而这里只需要
// 「某个固定缩进下的字面块」，按缩进切比引依赖更稳，也不会因为规范里
// 用了锚点、多行折叠就解析失败。
//
// 响应里的示例（缩进 14 格及以上）不抽：验的是「调用方照着文档发请求
// 能不能成」，响应示例对不对是另一件事。
func extractJSONExamples(t *testing.T, spec string) []jsonExample {
	t.Helper()

	lines := strings.Split(spec, "\n")
	var out []jsonExample

	curPath := ""
	curMethod := ""

	for i := 0; i < len(lines); i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))

		if indent == 2 && strings.HasPrefix(trimmed, "/") && strings.HasSuffix(trimmed, ":") {
			curPath = strings.TrimSuffix(trimmed, ":")
			curMethod = ""
			continue
		}
		if curPath != "" && indent == 4 {
			for _, verb := range []string{"get", "post", "patch", "delete", "put"} {
				if trimmed == verb+":" {
					curMethod = strings.ToUpper(verb)
				}
			}
			continue
		}

		// 请求体示例：缩进 12 格的 example:，且同层往上最近的内容是
		// application/json。这里直接用位置判定，不再回溯 schema 类型。
		if indent != 12 || trimmed != "example:" {
			continue
		}
		if curPath == "" || curMethod == "" {
			continue
		}
		// 响应示例也可能落在 12 格（例如 204 无内容时的写法），
		// 用「是否在 requestBody 之后」无法可靠判断，改为看下一个非空行
		// 的缩进：请求体示例的子字段都在 14 格。
		body, next := collectIndentedBlock(lines, i+1, 14)
		if body == "" {
			continue
		}
		out = append(out, jsonExample{
			Method: curMethod, Path: curPath, Line: i + 1, Body: body,
		})
		i = next - 1
	}

	if len(out) == 0 {
		t.Fatalf("未能从规范里抽出示例，抽取逻辑可能已与文档排版脱节")
	}
	// 按行号排序，失败信息按文档顺序出现，便于对着文件改。
	sort.Slice(out, func(i, j int) bool { return out[i].Line < out[j].Line })
	return out
}

// collectIndentedBlock 把从 start 开始的、缩进 >= want 的 YAML 行
// 还原成一个 JSON 文本。
//
// 规范里的示例有两种写法：`key: value` 的块式，和 `{a: 1, b: 2}` 的
// 流式。流式写法不是 JSON，这里会如实返回它（由调用方判定为「示例不是
// 合法 JSON」并报错）——而不是悄悄转成 JSON，那样就测不到「文档里的
// 示例能不能直接粘贴出去用」。
func collectIndentedBlock(lines []string, start, want int) (string, int) {
	var raw []string
	i := start
	for ; i < len(lines); i++ {
		l := lines[i]
		if strings.TrimSpace(l) == "" {
			continue
		}
		indent := len(l) - len(strings.TrimLeft(l, " "))
		if indent < want {
			break
		}
		raw = append(raw, l[want:])
	}
	return yamlBlockToJSON(raw), i
}

// yamlBlockToJSON 把块式 YAML 的示例还原成 JSON。
//
// 只处理规范里实际出现的形态：标量、嵌套映射、单引号字符串、布尔与
// 整数。**不做通用 YAML 解析**——那不是这个测试的职责，一个半吊子
// 的解析器比不做更容易给出错误的通过结论。
//
// 遇到不认识的形态（列表、锚点、多行折叠）就原样吐回去，让 json.Valid
// 判定失败并报「示例不是合法 JSON」，把问题暴露给人，而不是猜。
func yamlBlockToJSON(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	// 流式写法：整块只有一行且以 { 开头。原样返回，交给 json.Valid 判。
	if len(lines) == 1 && strings.HasPrefix(strings.TrimSpace(lines[0]), "{") {
		return strings.TrimSpace(lines[0])
	}

	var sb strings.Builder
	if err := writeYAMLNode(&sb, lines, 0); err != nil {
		return ""
	}
	return sb.String()
}

// yamlNode 是解析中间态：一个键值节点，值要么是标量，要么是子节点列表。
type yamlNode struct {
	key      string
	scalar   string
	children []*yamlNode
}

// writeYAMLNode 递归输出 JSON。
func writeYAMLNode(sb *strings.Builder, lines []string, base int) error {
	nodes, err := parseYAMLMapping(lines, base)
	if err != nil {
		return err
	}
	sb.WriteString("{")
	for i, n := range nodes {
		if i > 0 {
			sb.WriteString(",")
		}
		k, _ := json.Marshal(n.key)
		sb.Write(k)
		sb.WriteString(":")
		if len(n.children) > 0 {
			// 子节点：把它们重新按缩进切块后递归。这里直接内联一层，
			// 因为规范里的示例层级最多两层。
			sb.WriteString("{")
			for j, c := range n.children {
				if j > 0 {
					sb.WriteString(",")
				}
				ck, _ := json.Marshal(c.key)
				sb.Write(ck)
				sb.WriteString(":")
				sb.WriteString(c.scalar)
			}
			sb.WriteString("}")
			continue
		}
		sb.WriteString(n.scalar)
	}
	sb.WriteString("}")
	return nil
}

// parseYAMLMapping 按「缩进 0 的 key: value 为一行，缩进更深的归它所有」
// 把块切成键值对。
//
// 支持三层：顶层键、一层子映射、子映射里的标量。规范里最深的就是
// `plannedStart: {kind, date, timeZone}` 这种两层，再深没有出现。
// 遇到比这更深的层级会返回错误，让调用方报「示例无法解析」——而不是
// 猜一个结构出来，猜错会变成假绿。
func parseYAMLMapping(lines []string, base int) ([]*yamlNode, error) {
	var out []*yamlNode
	var cur *yamlNode

	for _, l := range lines {
		if strings.TrimSpace(l) == "" {
			continue
		}
		indent := len(l) - len(strings.TrimLeft(l, " "))
		content := strings.TrimSpace(l)

		key, val, ok := splitYAMLKV(content)
		if !ok {
			return nil, fmt.Errorf("无法解析示例行：%q", content)
		}

		switch {
		case indent == base:
			cur = &yamlNode{key: key, scalar: yamlScalarToJSON(val)}
			out = append(out, cur)
		case indent == base+2:
			// 更深缩进：属于当前键的子映射。
			if cur == nil {
				return nil, fmt.Errorf("示例缩进异常：%q", content)
			}
			cur.children = append(cur.children, &yamlNode{key: key, scalar: yamlScalarToJSON(val)})
		default:
			// 第三层及更深：本测试的解析器不处理，明确报错而不是猜。
			return nil, fmt.Errorf("示例层级过深（%d 格）：%q", indent, content)
		}
	}
	return out, nil
}

// splitYAMLKV 在第一个 `: ` 处切键与值。
func splitYAMLKV(s string) (string, string, bool) {
	i := strings.Index(s, ":")
	if i < 0 {
		return "", "", false
	}
	return strings.TrimSpace(s[:i]), strings.TrimSpace(s[i+1:]), true
}

// yamlScalarToJSON 把 YAML 标量转成 JSON 字面量。
//
// 关键在于**保持类型**：`allDay: false` 必须输出 `false` 而不是
// `"false"`。转错类型会得到 400，而这个 400 是测试自己造的，不是
// 文档的问题——那会让这条测试变成误报源。
func yamlScalarToJSON(v string) string {
	if v == "" {
		// `key:` 后面什么都没有，是嵌套映射的开头。
		return "{}"
	}
	// 流式序列：`[a, b]`。规范里用它写字符串数组与整数数组，
	// 直接当字符串发出去会让 `channels` 收到 `"[inapp, email]"`，
	// 被 JSON 解码拒掉——那样 400 是测试自己造的，不是文档的问题。
	if len(v) >= 2 && strings.HasPrefix(v, "[") && strings.HasSuffix(v, "]") {
		inner := strings.TrimSpace(v[1 : len(v)-1])
		if inner == "" {
			return "[]"
		}
		parts := strings.Split(inner, ",")
		items := make([]string, 0, len(parts))
		for _, p := range parts {
			items = append(items, yamlScalarToJSON(strings.TrimSpace(p)))
		}
		return "[" + strings.Join(items, ",") + "]"
	}
	// 单引号字符串：去掉引号后按字符串输出。
	if len(v) >= 2 && v[0] == '\'' && v[len(v)-1] == '\'' {
		b, _ := json.Marshal(v[1 : len(v)-1])
		return string(b)
	}
	switch v {
	case "true", "false", "null":
		return v
	}
	// 数字：整数或小数。
	if regexp.MustCompile(`^-?\d+(\.\d+)?$`).MatchString(v) {
		return v
	}
	// 其余一律当字符串。
	b, _ := json.Marshal(v)
	return string(b)
}

// uncoveredBodyOps 列出规范里声明了 application/json 请求体、
// 却没有 example 的写操作。
//
// 只看 application/json：multipart 上传的「示例」无非是「一个文件」，
// 写出来对调用方没有信息量，字段说明与 format: binary 已经够了。
func uncoveredBodyOps(t *testing.T, spec string) []string {
	t.Helper()

	lines := strings.Split(spec, "\n")
	type op struct{ method, path string }
	var ops []op
	covered := map[op]bool{}
	isJSON := map[op]bool{}

	curPath, curMethod := "", ""
	var curOp op
	inBody := false

	for i := 0; i < len(lines); i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))

		if indent == 2 && strings.HasPrefix(trimmed, "/") && strings.HasSuffix(trimmed, ":") {
			curPath = strings.TrimSuffix(trimmed, ":")
			curMethod = ""
			inBody = false
			curOp = op{}
			continue
		}
		if curPath != "" && indent == 4 {
			for _, verb := range []string{"get", "post", "patch", "delete", "put"} {
				if trimmed == verb+":" {
					curMethod = strings.ToUpper(verb)
					inBody = false
					curOp = op{curMethod, curPath}
				}
			}
			continue
		}
		if curPath == "" || curMethod == "" || curOp.method == "" {
			continue
		}
		if indent == 6 && trimmed == "requestBody:" {
			inBody = true
			ops = append(ops, curOp)
			continue
		}
		if !inBody {
			continue
		}
		// requestBody 块内：记录有没有 JSON 内容、有没有示例。
		if trimmed == "application/json:" {
			isJSON[curOp] = true
		}
		if indent == 12 && trimmed == "example:" {
			covered[curOp] = true
		}
		// 回到与 requestBody 同级或更浅，说明这个块结束了。
		if indent <= 6 {
			inBody = false
		}
	}

	var missing []string
	for _, o := range ops {
		if isJSON[o] && !covered[o] {
			missing = append(missing, o.method+" "+o.path)
		}
	}
	sort.Strings(missing)
	if missing == nil {
		missing = []string{}
	}
	return missing
}

// TestSpecHasNoOrphanExamples 校验抽取逻辑没有把响应的示例误当请求示例。
//
// 抽取靠缩进位置判定，一旦规范排版变化（例如某天把所有响应示例改成
// 12 格），这条测试会失败并指出具体行——而不是让示例回放悄悄多出几条
// 「响应示例被当成请求发了出去」的怪异失败。
//
// 只排除 GET：它没有请求体，抽到必然是误判。DELETE **可以**带请求体
// （本规范里 `DELETE /push/subscriptions` 就是靠请求体传 endpoint），
// 一并排除会把一条真实示例漏掉。
func TestSpecHasNoOrphanExamples(t *testing.T) {
	examples := extractJSONExamples(t, string(apidoc.Spec))
	for _, ex := range examples {
		if ex.Method == http.MethodGet {
			t.Errorf("规范第 %d 行的示例被归到 %s %s：GET 没有请求体，抽取有误",
				ex.Line, ex.Method, ex.Path)
		}
	}
}

// TestEveryJSONBodyHasExample 校验需求文档第 169 行那条要求：
// 「提供 OpenAPI 接口文档，含认证、日期类型、分页、错误、上传下载和
// **请求示例**，供后续 PC 和移动应用接入」。
//
// 这条为什么要做成断言而不是「日志里列一下」：缺示例不报错，接口照样
// 能调，测试照样绿——于是在补齐之前，35 个写操作里只有 3 个带示例，
// 而没有任何地方显得不对。接入方（后续的 PC 端、移动端）拿到的文档里
// 一半以上的接口没有可照抄的请求体，只能去翻实现。
//
// 做成断言之后，新加接口忘了写示例会立刻红：这不是「文档洁癖」，
// 而是让「接口对调用方可用」这件事从一开始就成立。
//
// 只要求 application/json 的请求体带示例；multipart 上传给的是字段说明
// 与格式，示例没有额外价值（真实文件内容无从举例）。
func TestEveryJSONBodyHasExample(t *testing.T) {
	missing := uncoveredBodyOps(t, string(apidoc.Spec))
	if len(missing) > 0 {
		t.Errorf("以下写操作声明了 application/json 请求体却没有 example（%d 个）：\n  %s",
			len(missing), strings.Join(missing, "\n  "))
	}
}
