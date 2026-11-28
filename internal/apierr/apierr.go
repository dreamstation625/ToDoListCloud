package apierr

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
)

// Code 是机器可读的错误标识，采用「领域.场景」形式。
// 新增错误码必须先在这里登记，避免实现中各写一套。
type Code string

const (
	// 参数与通用
	InvalidArgument    Code = "request.invalid_argument"
	Unauthorized       Code = "request.unauthorized"
	Forbidden          Code = "request.forbidden"
	NotFound           Code = "request.not_found"
	VersionConflict    Code = "request.version_conflict"
	PayloadTooLarge    Code = "request.payload_too_large"
	MethodNotAllowed   Code = "request.method_not_allowed"
	UnsupportedMedia   Code = "request.unsupported_media_type"
	RateLimited        Code = "request.rate_limited"
	CSRFFailed         Code = "request.csrf_failed"
	InternalUnexpected Code = "internal.unexpected"

	// 项目
	ProjectNotFound     Code = "project.not_found"
	ProjectCycle        Code = "project.cycle"
	ProjectNotEmpty     Code = "project.not_empty"
	ProjectNameConflict Code = "project.name_conflict"

	// 任务
	TaskNotFound           Code = "task.not_found"
	TaskTitleRequired      Code = "task.title_required"
	TaskInvalidRange       Code = "task.invalid_range"
	TaskInvalidTransition  Code = "task.invalid_state_transition"
	TaskHasChildren        Code = "task.has_children"
	TaskParentCrossProject Code = "task.parent_cross_project"
	TaskNestedSubtask      Code = "task.nested_subtask"

	// 依赖
	DependencySelfReference Code = "dependency.self_reference"
	DependencyDuplicate     Code = "dependency.duplicate"
	DependencyCycle         Code = "dependency.cycle"
	DependencyUnscheduled   Code = "dependency.unscheduled"

	// 重复
	RecurrenceInvalidRule       Code = "recurrence.invalid_rule"
	RecurrenceUnknownOccurrence Code = "recurrence.unknown_occurrence"
	RecurrenceSeriesPaused      Code = "recurrence.series_paused"

	// 附件
	AttachmentTooLarge        Code = "attachment.too_large"
	AttachmentUnsupportedType Code = "attachment.unsupported_type"
	AttachmentPreviewPending  Code = "attachment.preview_pending"
	AttachmentPreviewFailed   Code = "attachment.preview_failed"
	AttachmentInUse           Code = "attachment.in_use"
	AttachmentNotFound        Code = "attachment.not_found"

	// 提醒与渠道
	ReminderInvalidTarget     Code = "reminder.invalid_target"
	ChannelTestFailed         Code = "channel.test_failed"
	ChannelCredentialsMissing Code = "channel.credentials_missing"

	// 备份与恢复
	BackupVerifyFailed      Code = "backup.verify_failed"
	BackupFormatUnsupported Code = "backup.format_unsupported"
	RestorePrecheckFailed   Code = "restore.precheck_failed"
	RestoreHealthFailed     Code = "restore.health_check_failed"

	// 迁移
	MigrationSnapshotFailed Code = "migration.snapshot_failed"
	MigrationFailed         Code = "migration.failed"
)

// Error 是统一错误响应体。
type Error struct {
	Code    Code              `json:"code"`
	Message string            `json:"message"`
	Fields  map[string]string `json:"fields,omitempty"`
	// Status 是 HTTP 状态码，不参与序列化。
	Status int `json:"-"`
	// cause 保留底层错误，仅供日志。
	cause error
}

func (e *Error) Error() string {
	if e.cause != nil {
		return fmt.Sprintf("%s: %s", e.Code, e.cause.Error())
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

func (e *Error) Unwrap() error { return e.cause }

// New 构造一个错误，状态码由错误码推导。
func New(code Code, message string) *Error {
	return &Error{Code: code, Message: message, Status: statusFor(code)}
}

// Wrap 在保留错误码的同时附带底层错误，用于日志。
func Wrap(code Code, message string, cause error) *Error {
	return &Error{Code: code, Message: message, Status: statusFor(code), cause: cause}
}

// WithFields 附加字段级明细，用于表单校验。
func (e *Error) WithFields(f map[string]string) *Error {
	e.Fields = f
	return e
}

// CodeOf 取出错误对应的错误码，不是 *Error 时返回空串。
//
// 用于调用方判断「某类错误可以安全跳过」（例如批量清理时条目已被
// 上一轮级联删除带走），避免为了一个判断去写 errors.As 样板。
func CodeOf(err error) Code {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// statusFor 把错误码映射到 HTTP 状态码。
func statusFor(code Code) int {
	switch code {
	case InvalidArgument, TaskTitleRequired, TaskInvalidRange, TaskInvalidTransition,
		TaskParentCrossProject, TaskNestedSubtask, DependencySelfReference,
		DependencyUnscheduled, RecurrenceInvalidRule, ReminderInvalidTarget,
		// 渠道缺配置是「请求里要建的这条配置不完整」，属于请求问题。
		// 落到 default 会返回 500，用户看到的是「服务端崩了」，
		// 而实际只需把 host / from / to 填上。
		ChannelCredentialsMissing:
		return http.StatusBadRequest
	case Unauthorized:
		return http.StatusUnauthorized
	case Forbidden, CSRFFailed:
		return http.StatusForbidden
	case NotFound, ProjectNotFound, TaskNotFound, AttachmentNotFound:
		return http.StatusNotFound
	case VersionConflict, ProjectCycle, ProjectNotEmpty, ProjectNameConflict,
		TaskHasChildren, DependencyDuplicate, DependencyCycle,
		RecurrenceUnknownOccurrence, RecurrenceSeriesPaused, AttachmentInUse:
		return http.StatusConflict
	case PayloadTooLarge, AttachmentTooLarge:
		return http.StatusRequestEntityTooLarge
	case UnsupportedMedia, AttachmentUnsupportedType:
		return http.StatusUnsupportedMediaType
	case RateLimited:
		return http.StatusTooManyRequests
	case AttachmentPreviewPending:
		return http.StatusAccepted
	case MigrationFailed, MigrationSnapshotFailed:
		return http.StatusInternalServerError
	default:
		return http.StatusInternalServerError
	}
}

// Write 把错误写入响应。非 *Error 会被包装成 InternalUnexpected。
func Write(w http.ResponseWriter, err error) {
	var ae *Error
	if !errors.As(err, &ae) {
		ae = Wrap(InternalUnexpected, "服务内部错误", err)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(ae.Status)
	_ = json.NewEncoder(w).Encode(ae)
}
