// Package rpc 实现基于 Windows 命名管道的 NDJSON JSON-RPC 2.0 服务端与客户端。
package rpc

import (
	"errors"
	"fmt"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
)

// ErrClosed 表示客户端连接已关闭。
var ErrClosed = errors.New("rpc: client closed")

// CodedError 由业务错误实现，用于在 RPC 响应中指定自定义错误码。
type CodedError interface {
	error
	RPCCode() int
}

// Error 是 JSON-RPC 2.0 错误对象，同时实现 error 与 CodedError。
type Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	return fmt.Sprintf("rpc error %d: %s", e.Code, e.Message)
}

func (e *Error) RPCCode() int { return e.Code }

func NewError(code int, msg string) *Error {
	return &Error{Code: code, Message: msg}
}

func Errorf(code int, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

func ParseError(msg string) *Error {
	return NewError(api.ErrParse, msg)
}

func InvalidRequest(msg string) *Error {
	return NewError(api.ErrInvalidRequest, msg)
}

func MethodNotFound(method string) *Error {
	return Errorf(api.ErrMethodNotFound, "method not found: %s", method)
}

func InvalidParams(msg string) *Error {
	return NewError(api.ErrInvalidParams, msg)
}

func InternalError(msg string) *Error {
	return NewError(api.ErrInternal, msg)
}

func NotHandshaken() *Error {
	return NewError(api.ErrNotHandshaken, "handshake required: first request must be system.hello")
}

func ProtocolVersionMismatch(want, got int) *Error {
	return Errorf(api.ErrProtocolVersion, "protocol version mismatch: server=%d client=%d", want, got)
}

func PathNotDir(msg string) *Error {
	return NewError(api.ErrPathNotDir, msg)
}

func InvalidConfig(msg string) *Error {
	return NewError(api.ErrInvalidConfig, msg)
}

func SessionNotFound(msg string) *Error {
	return NewError(api.ErrSessionNotFound, msg)
}

func SessionRunning(msg string) *Error {
	return NewError(api.ErrSessionRunning, msg)
}

func TierUnavailable(msg string) *Error {
	return NewError(api.ErrTierUnavailable, msg)
}

func RequestNotFound(msg string) *Error {
	return NewError(api.ErrRequestNotFound, msg)
}

// Conflict 返回 -32053：同一幂等键被用于不同参数的请求。
func Conflict(msg string) *Error {
	return NewError(api.ErrTaskConflict, msg)
}

// ResultModeUnsupported 返回 -32054：请求的结果模式尚未实现，明确拒绝。
func ResultModeUnsupported(msg string) *Error {
	return NewError(api.ErrTaskResultUnsupported, msg)
}

// toWireError 把任意 error 转为回写给客户端的 Error；未实现 CodedError 时归入 api.ErrInternal。
func toWireError(err error) *Error {
	if err == nil {
		return nil
	}
	var rpcErr *Error
	if errors.As(err, &rpcErr) {
		return rpcErr
	}
	var coded CodedError
	if errors.As(err, &coded) {
		return &Error{Code: coded.RPCCode(), Message: err.Error()}
	}
	return &Error{Code: api.ErrInternal, Message: err.Error()}
}
