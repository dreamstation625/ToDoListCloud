// Package update 检查有没有比当前更新的正式版本。
//
// 数据来源是 GitHub 的公开 API（仓库已转为 public，匿名可读，
// 不需要 token）。检查由**服务端**发起而不是浏览器：自托管实例
// 常常部署在没有外网出口的内网里，浏览器能出网不代表服务端能；
// 反过来服务端能出网时，浏览器必然也能拿到结果。
//
// 三条刻意的设计约束：
//
//  1. **检查失败必须安静**。绝大多数自托管实例根本不联网，或者
//     运营商把 api.github.com 拦掉了。这种情况下界面不该出现任何
//     错误提示——用户没要求检查，是他打开应用时顺带发生的。
//     Check 因此把「失败」表达为 Available=false 而不是返回 error。
//
//  2. **版本比较不能靠字符串**。`v1.10.0` 按字符串排比 `v1.9.0` 小，
//     而它其实更新。这里按数字段逐个比。
//
//  3. **不跟随跳转、限制响应体大小**。这是个会对外发请求的组件，
//     输入来自外部。默认的 http.Client 会跟 10 次跳转，还得防着
//     对端返回一个几百 MB 的 body 把内存吃光。
package update

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Repo 是发布仓库，用来拼默认的 API 地址。
const Repo = "dreamstation625/ToDoListCloud"

// maxBody 限制响应体读取量。GitHub 的 release JSON 带上完整的
// 发行说明通常也就几十 KB，1 MiB 已经很宽松了。没有这个上限，
// 一个被劫持的 DNS 就能让我们读进任意大小的数据。
const maxBody = 1 << 20

// failBackoff 是检查失败后的冷却时间。
//
// 成功的结果缓存一小时，失败的结果也要挡一小会儿——否则当实例
// 根本没有外网出口时，每次页面刷新都会发起一次注定超时（20 秒）
// 的请求。用户每刷新一次就白等 20 秒，而且日志里会积累一堆
// 超时错误。
//
// 5 分钟而不是 60 秒：超时时间调大之后，退避期必须跟着长大，
// 否则「挡 60 秒、每次最坏等 20 秒」意味着实际有三分之一的时间
// 都在重试一个不通的出口。5 分钟足以覆盖用户连续刷新的场景，
// 网络恢复后也不会让人等太久。
const failBackoff = 5 * time.Minute

// 检查结果的状态。
//
// 前端要靠它区分三件**性质完全不同**的事，而这三件事在只有
// available 一个布尔位时长得一模一样：
//
//   - 已是最新：确实查过了，上游没有更新的正式版；
//   - 查不到：没连上 GitHub，我们对版本情况一无所知；
//   - 无法比对：dev 构建，压根没有可比的基准。
//
// 混用前两者是对用户说假话——界面上写「已是最新版本」，而实际
// 是这台机器连不上外网，用户会据此认为升级检查工作是正常的。
const (
	// StatusUpdate 存在更新的正式版本。
	StatusUpdate = "update"
	// StatusLatest 已是最新的正式版本。
	StatusLatest = "latest"
	// StatusUnsupported 当前版本无从比对（dev 构建或版本号不是 vX.Y.Z）。
	StatusUnsupported = "unsupported"
	// StatusUnavailable 查不到：无外网出口、被墙、配额耗尽、仓库没有正式发布。
	StatusUnavailable = "unavailable"
)

// ReleasesURL 是发行历史页。任何状态下都给前端，这样「已是最新」
// 的面板里也能提供一个「看看历史版本」的出口，而不是一片空白。
const ReleasesURL = "https://github.com/" + Repo + "/releases"

// Release 是检查结果的快照。
type Release struct {
	// Status 见上面的常量。**这是前端该看的第一个字段。**
	Status string `json:"status"`

	// Available 等价于 Status == StatusUpdate，保留它是为了让
	// 「要不要显示角标」这类判断不必写字符串比较。
	Available bool `json:"available"`

	// Current 是当前运行的版本，原样回显，方便前端对照显示。
	Current string `json:"current"`

	// Latest 是上游最新的正式版号。Status=latest 时也填，用来在
	// 「已是最新」的面板里显示「上游 v1.0.0」；查不到时为
	// 空串——**不要**在这里填当前版本冒充查到的结果。
	Latest string `json:"latest,omitempty"`

	// ReleasesURL 始终有值。
	ReleasesURL string `json:"releasesUrl"`

	// 以下字段只在 Status=update 时有值。
	Version string `json:"version,omitempty"`
	Notes   string `json:"notes,omitempty"`
	URL     string `json:"url,omitempty"`

	// PublishedAt 用指针：GitHub 偶尔返回 null，且 Available=false 时
	// 我们根本不填它。用 time.Time 会让 JSON 里出现
	// `0001-01-01T00:00:00Z`，前端把它当真实日期渲染成「1 年 1 月 1 日」。
	PublishedAt *time.Time `json:"publishedAt,omitempty"`

	Assets []Asset `json:"assets,omitempty"`

	// CheckedAt 是**这份数据是什么时候取到的**，不是本次请求的时间。
	//
	// 两者在缓存命中时会差出几十分钟。区分有意义：用户看到的是
	// 「上次检查于 21:05」，据此判断要不要自己点一次重新检查；
	// 若按请求时刻显示，界面上永远写着「刚刚检查」，反而骗人。
	CheckedAt time.Time `json:"checkedAt"`

	// Error 只在「检查过程出错」时有值，且**不返回给前端展示**，
	// 仅用于服务端日志。保留在结构里是为了便于测试断言失败原因。
	Error string `json:"-"`
}

// Asset 是发行物里的一个文件。
type Asset struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
	URL  string `json:"url"`
}

// Checker 查询 GitHub 上最新的正式版本。
//
// 缓存结果而不是每次请求都打 GitHub：一个页面刷新就发一次请求的话，
// 几台设备开着页面就能把匿名配额（每小时 60 次）吃光，之后整个
// 实例都查不到更新，而这期间界面上不会有任何变化——看起来就像
// 「永远没有新版本」。
type Checker struct {
	baseURL string
	client  *http.Client

	// ttl 是缓存有效期。GitHub 的匿名配额是 60 次/小时/IP，
	// 1 小时缓存意味着单实例最多每小时打一次，远低于配额。
	ttl time.Duration

	// 单次检查的超时。自托管实例可能挂着一条极慢的出口，
	// 不能让一个请求把整个页面拖住。
	timeout time.Duration

	// cached 是最近一次拿到的最新版本。
	//
	// 只缓存「查到了什么」——失败时不缓存 release，但会记录失败时间
	// 用于退避（见 failBackoff），避免实例没有外网时每次刷新都白等
	// 一次超时。
	cached *cachedEntry

	// mu 保护 cached。HTTP handler 天然并发，多个浏览器同时刷新
	// 就会同时进入 fetch，没有锁的话 -race 下必报数据竞争。
	mu sync.Mutex
}

// Option 用于调整默认行为，测试里主要用它替换 baseURL。
type Option func(*Checker)

// WithBaseURL 替换 API 根地址。测试指向本地 httptest 服务器用。
func WithBaseURL(u string) Option {
	return func(c *Checker) { c.baseURL = strings.TrimRight(u, "/") }
}

// WithHTTPClient 替换 HTTP 客户端。
func WithHTTPClient(h *http.Client) Option {
	return func(c *Checker) { c.client = h }
}

// WithTTL 替换缓存时长。
func WithTTL(d time.Duration) Option {
	return func(c *Checker) { c.ttl = d }
}

// New 构造检查器。
func New(opts ...Option) *Checker {
	c := &Checker{
		baseURL: "https://api.github.com",
		ttl:     time.Hour,
		// 20 秒是实测出来的，不是拍脑袋。
		//
		// 从国内访问 api.github.com，正常耗时 1.0~2.2 秒（含 TLS 握手），
		// 但走 Clash/mihomo TUN 或家用代理时会出现明显的长尾——同一个
		// 请求串行重试三次，最慢一次 2.2 秒，而偶发的 8 秒整点超时说明
		// 长尾远比这个长。原来的 8 秒会周期性失败，表现为「有时候能查到、
		// 有时候查不到」，用户看到角标时有时无却找不到规律。
		//
		// 20 秒的代价可控：结果被缓存（成功 1 小时、失败 60 秒），且
		// 检查是异步发生的（前端不等它），最坏情况只是这一个请求慢。
		timeout: 20 * time.Second,
		client: &http.Client{
			// 不跟随跳转：api.github.com 正常不会跳转，出现 3xx
			// 往往意味着被劫持或代理改写。跟随跳转等于把请求导向
			// 一个我们没校验过的地址。
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
			// client 自身的超时要比 ctx 宽松一点：ctx 是主约束，
			// 两者相等时可能出现在 ctx 到期的同一瞬间 client 也超时，
			// 拿到的错误信息就从「上下文取消」变成了一个更含糊的
			// 传输错误，不利于排查。
			Timeout: 25 * time.Second,
		},
	}
	for _, o := range opts {
		o(c)
	}
	return c
}

// cachedEntry 是缓存条目。
type cachedEntry struct {
	rel *releasePayload

	// at 是本次请求开始的时间。成功时它是数据的新鲜度基准，
	// 失败时它是退避的起点。
	at time.Time

	// err 非 nil 表示这一条是失败记录。失败条目同时把 rel 置空。
	err error
}

// releasePayload 是解析后的 GitHub 响应。
//
// fetchedAt 记录**这份数据是什么时候取到的**（不是解析时间）。
// 它随缓存条目一起流动，最终成为 Release.CheckedAt——缓存命中时
// 界面显示的「检查于」必须是数据真正的年龄，不能是本次请求的时刻。
type releasePayload struct {
	TagName     string    `json:"tag_name"`
	Name        string    `json:"name"`
	Body        string    `json:"body"`
	HTMLURL     string    `json:"html_url"`
	Prerelease  bool      `json:"prerelease"`
	Draft       bool      `json:"draft"`
	PublishedAt time.Time `json:"published_at"`
	Assets      []struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
		URL  string `json:"browser_download_url"`
	} `json:"assets"`

	// fetchedAt 不参与 JSON 编解码，只在本包内部流转。
	fetchedAt time.Time
}

func (c *Checker) fetch(ctx context.Context) (*releasePayload, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if e := c.cached; e != nil {
		// 成功条目按 ttl 计，失败条目按 failBackoff 计。两者都从
		// 条目创建时刻算起，所以统一用 time.Since(e.at) 判断。
		life := c.ttl
		if e.err != nil {
			life = failBackoff
		}
		if time.Since(e.at) < life {
			return e.rel, e.err
		}
	}

	p, err := c.doFetch(ctx)
	if err != nil {
		// 失败也留一条记录，只为触发退避；它不会让界面显示任何东西。
		c.cached = &cachedEntry{at: time.Now(), err: err}
		return nil, err
	}
	c.cached = &cachedEntry{rel: p, at: time.Now()}
	return p, nil
}

func (c *Checker) doFetch(ctx context.Context) (*releasePayload, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	url := fmt.Sprintf("%s/repos/%s/releases/latest", c.baseURL, Repo)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("构造请求: %w", err)
	}
	// GitHub 要求带 User-Agent，否则 403。
	req.Header.Set("User-Agent", "todolistcloud-update-check")
	req.Header.Set("Accept", "application/vnd.github+json")
	// 固定 API 版本，避免 GitHub 改默认行为时这里静默变化。
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求 GitHub: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		// 404 是常见情况：仓库还没有任何正式发布时 /releases/latest
		// 就返回 404。它不该被当成错误刷日志。
		return nil, fmt.Errorf("GitHub 返回 HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, fmt.Errorf("读取响应: %w", err)
	}

	var p releasePayload
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, fmt.Errorf("解析响应: %w", err)
	}
	p.fetchedAt = time.Now()
	return &p, nil
}

// Check 返回相对 current 的更新情况。
//
// 每条返回路径都必须给出明确的 Status。**不要留下「全都返回
// available=false」这种模糊态**——界面上版本号是常驻可点的，用户
// 点开看到的第一句话就是结论。把「没查到」说成「已是最新」是最
// 容易写出来、也最容易被用户当真的错误。
func (c *Checker) Check(ctx context.Context, current string) Release {
	out := Release{Current: current, ReleasesURL: ReleasesURL}

	cur := normalize(current)
	if cur == "" {
		// 开发构建（或版本号不是 vX.Y.Z）。不查、不报、不打日志。
		// 状态是 unsupported 而不是 latest：它可能比最新正式版还新，
		// 也可能压根不是正式构建，两种情况都不该说「已是最新」。
		out.Status = StatusUnsupported
		out.CheckedAt = time.Now()
		return out
	}

	p, err := c.fetch(ctx)
	if err != nil {
		out.Status = StatusUnavailable
		out.Error = err.Error()
		out.CheckedAt = time.Now()
		return out
	}
	// 数据不论是否命中缓存，都回报它真正的抓取时刻。
	out.CheckedAt = p.fetchedAt
	if p.TagName == "" {
		out.Status = StatusUnavailable
		out.Error = "响应里没有 tag_name"
		return out
	}
	// 预发布（dev-build）不提示：它每次推送 dev 都会变，提示它等于
	// 每次推送都通知用户「有新版本」，而那个版本本来就是试验性的。
	//
	// 但状态给 latest 是不对的——我们确实查到了东西，只是它不算
	// 正式发布。归到 unavailable，前端会说「暂时查不到正式版本」，
	// 而不是断言「已是最新」。
	if p.Draft || p.Prerelease {
		out.Status = StatusUnavailable
		out.Error = "上游最新的发布是预发布，不作为可比基准"
		return out
	}

	latest := normalize(p.TagName)
	if latest == "" {
		out.Status = StatusUnavailable
		out.Error = "tag 不是 vX.Y.Z 形式: " + p.TagName
		return out
	}

	// 查到了正式版号就填上——「已是最新」的面板要靠它说明
	// 「你已经是 v1.0.0，上游也是 v1.0.0」。
	out.Latest = p.TagName

	if !newer(latest, cur) {
		out.Status = StatusLatest
		return out
	}

	out.Status = StatusUpdate
	out.Available = true
	out.Version = p.TagName
	out.Notes = p.Body
	out.URL = p.HTMLURL
	if !p.PublishedAt.IsZero() {
		at := p.PublishedAt
		out.PublishedAt = &at
	}
	for _, a := range p.Assets {
		out.Assets = append(out.Assets, Asset{Name: a.Name, Size: a.Size, URL: a.URL})
	}
	return out
}

// normalize 把版本号规整成 "1.2.3"。
//
// 认不出的一律返回空串，由调用方决定怎么处理——**不要**在这里
// 猜一个默认值，否则 "dev-build-24-g2b0bcc1" 这种会被拼成某个
// 假版本，进而和真实版本比对出荒唐的结论。
func normalize(v string) string {
	v = strings.TrimSpace(v)
	v = strings.TrimPrefix(v, "v")
	// 只保留主版本段，丢掉 -rc1 / +build / .dirty 这类后缀。
	if i := strings.IndexAny(v, "-+"); i >= 0 {
		v = v[:i]
	}
	if v == "" {
		return ""
	}
	parts := strings.Split(v, ".")
	if len(parts) < 2 {
		return ""
	}
	for _, p := range parts {
		if p == "" {
			return ""
		}
		if _, err := strconv.Atoi(p); err != nil {
			return ""
		}
	}
	return v
}

// newer 判断 a 是否严格大于 b。两者都应是 normalize 过的。
//
// **不能直接用字符串比较**：`1.10.0` > `1.9.0` 才是对的，而字符串
// 比较会得出相反的结论。逐段转成整数比。
func newer(a, b string) bool {
	as := strings.Split(a, ".")
	bs := strings.Split(b, ".")
	n := len(as)
	if len(bs) > n {
		n = len(bs)
	}
	for i := 0; i < n; i++ {
		av, bv := 0, 0
		if i < len(as) {
			av, _ = strconv.Atoi(as[i])
		}
		if i < len(bs) {
			bv, _ = strconv.Atoi(bs[i])
		}
		if av != bv {
			return av > bv
		}
	}
	return false
}
