package server

import (
	"context"
	"time"
)

// recurrenceTick 是物化作业的轮询间隔。
//
// 选 1 分钟而不是「算好下一次的精确时刻再睡到那时候」：重复的最小粒度
// 是日（完成后重复才有小时），一分钟的滞后对个人待办没有可感知影响，
// 而精确定时器要处理系统休眠、时钟回拨、配置变更导致的重排，复杂度和
// 收益完全不成比例。
const recurrenceTick = time.Minute

// StartRecurrenceLoop 启动重复实例的物化循环。
//
// 两件事按顺序做完才进入循环：
//
//  1. 启动补齐 —— 补上停机期间到期的实例；
//  2. 定时物化 —— 每分钟推进一次。
//
// 启动补齐放在 goroutine 里而不是阻塞 serve：一个坏掉的系列不该让
// 整个服务起不来。补齐失败只记日志，进程照常提供 HTTP 服务。
func (s *Server) StartRecurrenceLoop(ctx context.Context) {
	go func() {
		// 启动补齐。等一秒再跑，让 HTTP 先起来——补齐可能涉及上千条
		// 实例，没必要让页面在它跑完之前一直等不到响应。
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}

		s.catchUpOnStart()
		s.materializeDue()

		ticker := time.NewTicker(recurrenceTick)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				s.log.Info("重复物化循环已停止")
				return
			case <-ticker.C:
				s.materializeDue()
			}
		}
	}()
}

// catchUpOnStart 补齐停机期间应当发生的实例。
func (s *Server) catchUpOnStart() {
	started := time.Now()
	results, err := s.series.MaterializeAll(time.Now())
	if err != nil {
		s.log.Warn("启动补齐重复实例失败", "error", err)
		return
	}
	created, skipped := 0, 0
	for _, r := range results {
		created += r.Created
		skipped += r.Skipped
	}
	if len(results) == 0 {
		return // 没有系列要补，不必每次都打一行日志。
	}
	s.log.Info("启动补齐重复实例完成",
		"series", len(results), "created", created, "skipped", skipped,
		"duration", time.Since(started).Round(time.Millisecond).String())
}

// materializeDue 把已到期的发生落成真实任务。
func (s *Server) materializeDue() {
	results, err := s.series.MaterializeAll(time.Now())
	if err != nil {
		s.log.Warn("物化重复实例失败", "error", err)
		return
	}
	created := 0
	for _, r := range results {
		created += r.Created
	}
	if created > 0 {
		s.log.Info("已物化重复实例", "created", created)
	}
}
