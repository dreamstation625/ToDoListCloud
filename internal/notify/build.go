package notify

// 本文件把六个渠道装配成一个 Registry。
//
// 单独一个文件而不是塞进 notify.go：装配逻辑依赖文件系统（VAPID 密钥）
// 与数据库（订阅表），而 notify.go 里的抽象层刻意不依赖具体存储。
// 分开之后，写渠道测试时可以直接构造一个只含目标渠道的 Registry，
// 不必为了测一个 webhook 而去准备密钥目录。

// Options 是装配所需的依赖。
type Options struct {
	Pools Pools
	// ConfigDir 是 VAPID 密钥的落盘目录。通常取 DataDir。
	ConfigDir string
	// Subject 是 VAPID 的联系地址（mailto:xxx 或 https://...）。
	Subject string
}

// Config 是装配的结果，把各渠道与它们的存储一并交出去。
type Config struct {
	Registry *Registry
	Channels *ChannelStore
	Notifs   *NotificationStore
	Push     *PushStore
	VAPID    *VAPID
	// VAPIDErr 保留了密钥加载失败的原始原因。
	//
	// 加载失败不让整个服务起不来：没有推送密钥时其它五个渠道仍然可用，
	// 而「因为密钥文件权限不对导致整个待办应用打不开」是不可接受的。
	// 界面通过 Statuses 看到 webpush 未配置，运维据此去查这个原因。
	VAPIDErr error
}

// Build 装配全部渠道。
func Build(opt Options) *Config {
	channels := NewChannelStore(opt.Pools)
	push := NewPushStore(opt.Pools)

	cfg := &Config{
		Channels: channels,
		Notifs:   NewNotificationStore(opt.Pools),
		Push:     push,
	}

	vapid, err := LoadOrCreateVAPID(opt.ConfigDir, opt.Subject)
	if err != nil {
		cfg.VAPIDErr = err
	} else {
		cfg.VAPID = vapid
	}

	cfg.Registry = NewRegistry(
		NewInAppSink(opt.Pools),
		NewPushSink(vapid, push),
		NewEmailSink(channels),
		NewWebhookSink(ChannelDingTalk, channels),
		NewWebhookSink(ChannelFeishu, channels),
		NewWebhookSink(ChannelWebhook, channels),
	)
	return cfg
}

// MessageFor 把一条提醒作业的载荷转成待投递的通知。
//
// 放在本包而不是调度器里：载荷的字段名是 reminder 包的内部约定，
// 但「怎么拼成通知」属于投递侧的知识。放在一处，六个渠道看到的内容
// 才是一致的。
func MessageFor(title, body, resourceType, resourceID, link string) Message {
	return Message{
		Title:        title,
		Body:         body,
		ResourceType: resourceType,
		ResourceID:   resourceID,
		URL:          link,
	}
}
