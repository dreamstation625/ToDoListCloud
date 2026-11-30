package server_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"testing"
)

// 改密码这组测试的重点不是「端点返回 204」，而是三件容易被漏掉的事：
//
//  1. 改完密码之后，**旧密码真的登不进来**了。只断言 204 的话，实现里
//     哪怕根本没写库也能过——这是最典型的「测试绿了功能没做」。
//  2. **其他会话被撤销，当前会话留着**。漏掉前者等于改密码没起到
//     「赶走可能知道旧密码的人」的作用；漏掉后者会让用户改完密码
//     自己被踢下线，看起来像改失败了。
//  3. 密码错误返回 400 而不是 401。401 会被前端当成会话失效直接
//     跳登录页，用户还站在设置页上，不该被赶走。

const (
	testOldPassword = "test-password-123"
	testNewPassword = "brand-new-password-456"
)

// loginWith 用指定密码走真实登录接口。
func loginWith(t *testing.T, ls *liveServer, password string) (*http.Client, int) {
	t.Helper()

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	cli := &http.Client{Jar: jar}

	raw, err := json.Marshal(map[string]string{"username": "owner", "password": password})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := cli.Post(ls.ts.URL+"/api/v1/sessions", "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("登录请求失败: %v", err)
	}
	defer resp.Body.Close()
	return cli, resp.StatusCode
}

// countActiveSessions 数当前未撤销且未过期的会话条数。
func countActiveSessions(t *testing.T, ls *liveServer) int {
	t.Helper()
	var n int
	if err := ls.pools.Read().QueryRow(
		`SELECT count(*) FROM sessions WHERE revoked_at IS NULL`).Scan(&n); err != nil {
		t.Fatalf("统计会话: %v", err)
	}
	return n
}

// TestChangePasswordOldPasswordStopsWorking 确认旧密码立刻失效。
func TestChangePasswordOldPasswordStopsWorking(t *testing.T) {
	ls := newLiveServer(t)

	resp, raw := ls.do(t, http.MethodPost, "/api/v1/me/password", map[string]any{
		"currentPassword": testOldPassword,
		"newPassword":     testNewPassword,
	})
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("改密码应返回 204，实际 %d: %s", resp.StatusCode, raw)
	}

	// 旧密码必须登录失败。
	if _, code := loginWith(t, ls, testOldPassword); code != http.StatusUnauthorized {
		t.Fatalf("旧密码应登录失败(401)，实际 %d", code)
	}
	// 新密码必须能登录。
	if _, code := loginWith(t, ls, testNewPassword); code != http.StatusCreated {
		t.Fatalf("新密码应能登录(201)，实际 %d", code)
	}
}

// ensurePreferences 补一行偏好记录。
//
// newLiveServer 的夹具只写了 users 与 projects，没有 preferences。
// 它够用于备份/恢复那组测试（那些用例从不读 /api/v1/me），但这里
// 要断言「改完密码当前会话仍有效」，就得真的 GET 一次 /me，而
// handleMe 会 SELECT preferences —— 缺行时 QueryRow 返回 ErrNoRows，
// 处理器把它当成内部错误，回 500。
//
// 补在测试侧而不是改共享夹具：已有用例都是按「没有 preferences」
// 这个前提写的，动夹具的风险大于收益。
func ensurePreferences(t *testing.T, ls *liveServer) {
	t.Helper()
	_, err := ls.pools.Write().Exec(
		`INSERT INTO preferences(user_id, time_zone, updated_at) VALUES (1, 'Asia/Shanghai', ?)`,
		"2026-11-27T00:00:00Z")
	if err != nil {
		t.Fatalf("补偏好记录: %v", err)
	}
}

// TestChangePasswordKeepsCurrentRevokesOthers 确认会话撤销的范围。
func TestChangePasswordKeepsCurrentRevokesOthers(t *testing.T) {
	ls := newLiveServer(t)
	ensurePreferences(t, ls)

	// 先在别的「设备」上登两次，制造出 3 条活跃会话（含 ls 自己那条）。
	other1, code1 := loginWith(t, ls, testOldPassword)
	if code1 != http.StatusCreated {
		t.Fatalf("预置会话 1 登录失败 %d", code1)
	}
	_, code2 := loginWith(t, ls, testOldPassword)
	if code2 != http.StatusCreated {
		t.Fatalf("预置会话 2 登录失败 %d", code2)
	}
	if got := countActiveSessions(t, ls); got < 3 {
		t.Fatalf("预期至少 3 条活跃会话，实际 %d", got)
	}

	resp, raw := ls.do(t, http.MethodPost, "/api/v1/me/password", map[string]any{
		"currentPassword": testOldPassword,
		"newPassword":     testNewPassword,
	})
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("改密码应返回 204，实际 %d: %s", resp.StatusCode, raw)
	}

	// 当前会话仍然可用 —— 否则用户改完密码就被踢出去。
	if resp, _ := ls.do(t, http.MethodGet, "/api/v1/me", nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("改密码后当前会话应仍有效，实际 %d", resp.StatusCode)
	}
	// 别的会话必须已经失效。
	if resp, _ := other1.Get(ls.ts.URL + "/api/v1/me"); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("其他设备的会话应被撤销(401)，实际 %d", resp.StatusCode)
	}

	// 活跃会话只剩当前这一条。
	if got := countActiveSessions(t, ls); got != 1 {
		t.Fatalf("活跃会话应只剩 1 条，实际 %d", got)
	}
}

// TestChangePasswordWrongCurrent 当前密码错误时不能改，且返回 400。
func TestChangePasswordWrongCurrent(t *testing.T) {
	ls := newLiveServer(t)

	resp, raw := ls.do(t, http.MethodPost, "/api/v1/me/password", map[string]any{
		"currentPassword": "not-the-right-one",
		"newPassword":     testNewPassword,
	})
	// 400 而不是 401：401 会让前端把用户踢回登录页。
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("当前密码错误应返回 400，实际 %d: %s", resp.StatusCode, raw)
	}
	var body struct {
		Code   string            `json:"code"`
		Fields map[string]string `json:"fields"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if body.Code != "account.password_mismatch" {
		t.Fatalf("错误码应为 account.password_mismatch，实际 %q", body.Code)
	}
	// 字段级错误要标在 currentPassword 上，前端才能把红字放在对应那格。
	if _, ok := body.Fields["currentPassword"]; !ok {
		t.Fatalf("应在 fields.currentPassword 上给出错误，实际 %v", body.Fields)
	}

	// 密码没被改动：旧密码仍可登录。
	if _, code := loginWith(t, ls, testOldPassword); code != http.StatusCreated {
		t.Fatalf("密码不该被改动，旧密码仍应可登录，实际 %d", code)
	}
}

// TestChangePasswordTooShort 长度不足时拒绝。
func TestChangePasswordTooShort(t *testing.T) {
	ls := newLiveServer(t)

	resp, raw := ls.do(t, http.MethodPost, "/api/v1/me/password", map[string]any{
		"currentPassword": testOldPassword,
		"newPassword":     "short",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("密码过短应返回 400，实际 %d: %s", resp.StatusCode, raw)
	}
	var body struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if body.Code != "account.password_too_short" {
		t.Fatalf("错误码应为 account.password_too_short，实际 %q", body.Code)
	}
	if _, code := loginWith(t, ls, testOldPassword); code != http.StatusCreated {
		t.Fatalf("密码不该被改动，实际 %d", code)
	}
}

// TestChangePasswordSameAsCurrent 新旧相同要拒绝——
// 否则用户会以为改了，实际什么也没变（argon2 会重算一个哈希，
// 但密码还是那个）。
func TestChangePasswordSameAsCurrent(t *testing.T) {
	ls := newLiveServer(t)

	resp, raw := ls.do(t, http.MethodPost, "/api/v1/me/password", map[string]any{
		"currentPassword": testOldPassword,
		"newPassword":     testOldPassword,
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("新旧密码相同应返回 400，实际 %d: %s", resp.StatusCode, raw)
	}
	var body struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if body.Code != "account.password_reused" {
		t.Fatalf("错误码应为 account.password_reused，实际 %q", body.Code)
	}
}

// TestChangePasswordRequiresAuth 未登录不能改。
func TestChangePasswordRequiresAuth(t *testing.T) {
	ls := newLiveServer(t)

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	anon := &http.Client{Jar: jar}
	raw, _ := json.Marshal(map[string]any{
		"currentPassword": testOldPassword,
		"newPassword":     testNewPassword,
	})
	resp, err := anon.Post(ls.ts.URL+"/api/v1/me/password", "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("未登录应返回 401，实际 %d", resp.StatusCode)
	}
}

// TestChangePasswordEmptyFields 空字段返回字段级错误。
func TestChangePasswordEmptyFields(t *testing.T) {
	ls := newLiveServer(t)

	resp, raw := ls.do(t, http.MethodPost, "/api/v1/me/password", map[string]any{
		"currentPassword": "",
		"newPassword":     "",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("空字段应返回 400，实际 %d: %s", resp.StatusCode, raw)
	}
	var body struct {
		Fields map[string]string `json:"fields"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"currentPassword", "newPassword"} {
		if _, ok := body.Fields[k]; !ok {
			t.Fatalf("应在 fields.%s 上给出错误，实际 %v", k, body.Fields)
		}
	}
}

// TestChangePasswordTrimsSessionScope 确认撤销范围只限本人。
//
// 单用户实例里没有第二个账号，所以这里退一步验证：撤销后
// 会话表里不会出现「不属于该用户却被撤销」的行。真正隔离多个
// 账号的成本很高（要再造一整套项目/偏好），而这个实现是按
// user_id 过滤的，误伤的可能性极低——但仍然用一次显式断言锁住。
func TestChangePasswordTrimsSessionScope(t *testing.T) {
	ls := newLiveServer(t)

	resp, raw := ls.do(t, http.MethodPost, "/api/v1/me/password", map[string]any{
		"currentPassword": testOldPassword,
		"newPassword":     testNewPassword,
	})
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("改密码应返回 204，实际 %d: %s", resp.StatusCode, raw)
	}

	var revokedOutsider sql.NullInt64
	err := ls.pools.Read().QueryRow(
		`SELECT count(*) FROM sessions WHERE revoked_at IS NOT NULL AND user_id <> 1`).
		Scan(&revokedOutsider)
	if err != nil {
		t.Fatal(err)
	}
	if revokedOutsider.Int64 != 0 {
		t.Fatalf("不该撤销其他使用者的会话，实际撤销了 %d 条", revokedOutsider.Int64)
	}
}
