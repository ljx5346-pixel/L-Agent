package runtime

import (
	"fmt"
	"net"
)

const maxPortPickAttempts = 16

// allocateLoopbackPort 在 127.0.0.1 上分配一个空闲端口，并避开管理器内已登记的活跃端口。
func (m *Manager) allocateLoopbackPort(draftKey string) (int, error) {
	for range maxPortPickAttempts {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return 0, fmt.Errorf("%w: 分配回环端口失败: %v", ErrStartFailed, err)
		}
		addr, ok := ln.Addr().(*net.TCPAddr)
		_ = ln.Close()
		if !ok || addr.Port <= 0 {
			continue
		}
		port := addr.Port
		m.mu.Lock()
		owner, taken := m.usedPorts[port]
		if !taken || owner == draftKey {
			m.usedPorts[port] = draftKey
			m.mu.Unlock()
			return port, nil
		}
		m.mu.Unlock()
	}
	return 0, fmt.Errorf("%w: 无法在 127.0.0.1 分配可用端口", ErrStartFailed)
}

// releasePort 释放稿件占用的回环端口登记。
func (m *Manager) releasePort(draftKey string, port int) {
	if port <= 0 {
		return
	}
	m.mu.Lock()
	if owner, ok := m.usedPorts[port]; ok && owner == draftKey {
		delete(m.usedPorts, port)
	}
	m.mu.Unlock()
}
