//go:build !windows

package term

import "fmt"

type ptySession struct{}

func startPTY(string, string, []string, map[string]string, int, int) (*ptySession, error) {
	return nil, fmt.Errorf("%w: ConPTY 仅支持 Windows 平台", ErrStartFailed)
}

func (*ptySession) read([]byte) (int, error) { return 0, ErrClosed }
func (*ptySession) beginWrite() bool         { return false }
func (*ptySession) endWrite()                {}
func (*ptySession) closeWriters()            {}
func (*ptySession) write([]byte) error       { return ErrClosed }
func (*ptySession) resize(int, int) error    { return ErrClosed }
func (*ptySession) wait() (int, error)       { return -1, ErrClosed }
func (*ptySession) terminate()               {}
func (*ptySession) closeConPTY()             {}
func (*ptySession) closeHandles()            {}
