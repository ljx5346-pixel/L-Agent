// Package store 是服务进程的持久化层：config.yaml 与 state.db。
// 本包不依赖 api、rpc、bus，错误以哨兵形式暴露，由 daemon 层映射为 RPC 错误码。
package store

import "errors"

var (
	// ErrPathNotDir 表示路径不存在或不是目录，daemon 层映射为 -32010。
	ErrPathNotDir = errors.New("路径不存在或不是目录")
	// ErrInvalidConfig 表示配置取值非法，daemon 层映射为 -32011。
	ErrInvalidConfig = errors.New("配置取值非法")
	// ErrNotFound 表示目标记录不存在，daemon 层映射为 -32020。
	ErrNotFound = errors.New("记录不存在")
	// ErrConflict 表示同一幂等键对应的请求指纹与已有记录不一致，daemon 层映射为 -32013。
	ErrConflict = errors.New("请求与已有记录冲突")
)
