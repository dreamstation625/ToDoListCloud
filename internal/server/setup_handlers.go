package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/auth"
)

// handleGetSetup 处理 GET /api/v1/setup。
//
// 回答一个只有两种答案的问题：这台实例现在需不需要初始化。
//
// 免鉴权是必然的——首启时服务端还没有任何账号可以拿来验身份，
// 前端在登录页之前就得知道该显示「设置账号」还是「登录」。这里
// 不泄露任何东西：返回值只有「有没有账号」一个布尔，以及本实例的
// 时区默认值（那本来就在 /api/v1/meta 里公开）。
//
// 不复用 /api/v1/meta：那个端点的语义是「实例静态信息」，会随版本
// 一直加字段；而 needsSetup 是**会变**的状态，混进去会让「meta 可以
// 随便缓存」这个前提失效。
func (s *Server) handleGetSetup(w http.ResponseWriter, r *http.Request) {
	need, err := s.auth.NeedsSetup(r.Context())
	if err != nil {
		apierr.Write(w, apierr.Wrap(apierr.InternalUnexpected, "检查初始化状态失败", err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"needsSetup": need,
		// 前端把时区预填进表单，用户不用自己敲 Asia/Shanghai。
		"defaultTimeZone": s.cfg.TimeZone,
		// 前端把用户名预填进表单。默认值由服务端给而不是前端写死，
		// 这样命令行、env 引导、页面设置三处永远一致。
		"defaultUsername": auth.DefaultUsername,
		// 用 env 引导时，管理员已经配好了账号，界面就不该再引导
		// 用户去「创建账号」——否则同一件事有两个入口，且其中一个
		// 一提交就必然 409。
		"bootstrapConfigured": s.cfg.BootstrapUsername != "",
	})
}

// handleSetup 处理 POST /api/v1/setup，创建第一位使用者。
//
// 成功后直接下发会话 Cookie，用户填完表单就进主界面，不用再登录一次。
// 那个「刚设完密码又被要求输一遍」的空转是最没必要的摩擦。
func (s *Server) handleSetup(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
		TimeZone string `json:"timeZone"`
	}
	if err := decodeJSON(r, &body); err != nil {
		apierr.Write(w, err)
		return
	}

	// 字段级错误分开报，前端才能把红字标到具体那一格。
	//
	// 用户名不再是必填：留空就按默认 admin 建号（由 auth.Setup 兜底）。
	// 只校验长度——超长更可能是粘贴错了东西，而不是真的想要 65 个字的名字。
	fields := map[string]string{}
	username := strings.TrimSpace(body.Username)
	if utf8.RuneCountInString(username) > 64 {
		fields["username"] = "最多 64 个字符"
	}
	if body.Password == "" {
		fields["password"] = "必填"
	} else if len(body.Password) < auth.MinPasswordLen {
		fields["password"] = fmt.Sprintf("至少 %d 位", auth.MinPasswordLen)
	}
	if len(fields) > 0 {
		apierr.Write(w, apierr.New(apierr.InvalidArgument, "请检查填写内容").WithFields(fields))
		return
	}

	res, err := s.auth.Setup(r.Context(), auth.SetupInput{
		Username:  username,
		Password:  body.Password,
		TimeZone:  body.TimeZone,
		UserAgent: r.UserAgent(),
		RemoteIP:  auth.ClientIP(r, s.cfg.TrustProxy),
	})
	switch {
	case errors.Is(err, auth.ErrSetupClosed):
		// 409 而不是 403：不是「你没资格」，而是「这个动作的时机过了」。
		// 前端收到它就切到登录页——典型的场景是用户在两个标签页里
		// 同时开着设置页，后提交的那个。
		apierr.Write(w, apierr.New(apierr.VersionConflict, "该实例已完成初始化，请直接登录"))
		return
	case errors.Is(err, auth.ErrPasswordTooShort):
		apierr.Write(w, apierr.New(apierr.PasswordTooShort,
			fmt.Sprintf("密码至少 %d 位", auth.MinPasswordLen)).
			WithFields(map[string]string{"password": fmt.Sprintf("至少 %d 位", auth.MinPasswordLen)}))
		return
	case err != nil:
		apierr.Write(w, apierr.Wrap(apierr.InternalUnexpected, "创建账号失败", err))
		return
	}

	s.auth.SetCookies(w, r, res)
	writeJSON(w, http.StatusCreated, map[string]any{
		"username":  res.Username,
		"expiresAt": res.ExpiresAt.UTC().Format("2006-01-02T15:04:05Z"),
		"csrfToken": res.CSRFToken,
	})
}

// BootstrapFromEnv 按环境变量创建第一位使用者，供 serve 启动时调用。
//
// 与 POST /api/v1/setup 走的是同一段 Service.Setup，所以「只跑一次」、
// 事务性、收件箱与偏好的初始化完全一致——两条入口只是触发方式不同，
// 不该各自长出一套逻辑。
//
// 三种结果都返回 nil，因为它们都不是错误：
//   - 没配 env：什么都不做，等用户在页面上设置；
//   - 已经初始化过：不动现有账号。**不会**用 env 里的密码覆盖它，
//     否则「改过密码的用户重启一次就回到初始密码」；
//   - 刚建好：记一条日志，让运维知道这次启动做了什么。
//
// 只有真正失败（数据库出错、密码太短）才返回 error，由调用方决定
// 是终止启动还是仅记录。密码太短属于配置错误，应当终止——静默放过
// 会让实例起在「连不上也设不了」的状态里。
func (s *Server) BootstrapFromEnv(ctx context.Context) error {
	cfg := s.cfg
	if cfg.BootstrapUsername == "" {
		return nil
	}

	need, err := s.auth.NeedsSetup(ctx)
	if err != nil {
		return fmt.Errorf("检查初始化状态: %w", err)
	}
	if !need {
		// 账号已存在。这里只提示一句，不改任何东西——env 是「首次
		// 建号」的手段，不是「每次启动都重置密码」的手段。
		s.log.Info("已存在使用者账号，忽略引导配置",
			"user", cfg.BootstrapUsername,
			"hint", "如需改密码请用 reset-password 子命令")
		return nil
	}

	_, err = s.auth.Setup(ctx, auth.SetupInput{
		Username:  cfg.BootstrapUsername,
		Password:  cfg.BootstrapPassword,
		TimeZone:  cfg.TimeZone,
		UserAgent: "bootstrap (TODOLIST_BOOTSTRAP_USER)",
	})
	if err != nil {
		if errors.Is(err, auth.ErrPasswordTooShort) {
			return fmt.Errorf("TODOLIST_BOOTSTRAP_PASSWORD 至少 %d 位", auth.MinPasswordLen)
		}
		return fmt.Errorf("按环境变量创建使用者: %w", err)
	}

	s.log.Info("已按环境变量创建使用者", "user", cfg.BootstrapUsername)
	return nil
}
