// Package observe 将本机隔离浏览器的页面状态绑定到工作区内一个确定的预览租约。
package observe

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/design/catalog"
	"github.com/ljx5346-pixel/L-Agent/internal/design/preview"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/browser"
)

var (
	ErrInvalid     = errors.New("观察参数无效")
	ErrExpired     = errors.New("观察会话已失效或稿件已变化，请省略 observationId 重新定位")
	ErrUnavailable = errors.New("观察服务不可用")
)

// 每个会话独占一个 Chromium 进程树，允许两组并排比较，十分钟后无条件回收。
const (
	maxSessions = 4
	lifetime    = 10 * time.Minute
)

// Manager 与 daemon 的设计服务同寿命，须先于预览管理器关闭。
type Manager struct {
	store    *catalog.Store
	preview  *preview.Manager
	mu       sync.Mutex
	sessions map[string]*session
	closed   bool
	wg       sync.WaitGroup
}

type session struct {
	// 串行化定位、交互、读图和关闭，避免同一页的并发操作混入对方结果。
	mu     sync.Mutex
	id     string
	target api.DesignObserveParams
	dir    string
	lease  string
	status preview.Status
	page   *browser.DesignPage
	timer  *time.Timer
}

func NewManager(store *catalog.Store, prev *preview.Manager) *Manager {
	return &Manager{store: store, preview: prev, sessions: make(map[string]*session)}
}

func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	var sessions []*session
	for _, s := range m.sessions {
		sessions = append(sessions, s)
	}
	m.mu.Unlock()
	for _, s := range sessions {
		m.release(s)
	}
	m.wg.Wait()
}

func (m *Manager) release(s *session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m.removeLocked(s)
}

func (m *Manager) removeLocked(s *session) {
	m.mu.Lock()
	if m.sessions[s.id] != s {
		m.mu.Unlock()
		return
	}
	delete(m.sessions, s.id)
	m.mu.Unlock()
	defer m.wg.Done()
	s.timer.Stop()
	if s.page != nil {
		s.page.Close()
	}
	if s.lease != "" {
		_, _ = m.preview.CloseLease(s.lease, false)
	}
}

func normalize(p *api.DesignObserveParams) error {
	p.Page = strings.TrimSpace(p.Page)
	if len(p.Page) > 2048 || p.Revision < 0 {
		return fmt.Errorf("%w: page 不超过 2048 字节，revision 不能为负数", ErrInvalid)
	}
	u, err := url.Parse(p.Page)
	if err != nil || u.Scheme != "" || u.Host != "" || strings.HasPrefix(p.Page, "//") || strings.Contains(u.Path, "\\") {
		return fmt.Errorf("%w: page 只接受相对页面或 hash 路由", ErrInvalid)
	}
	if p.ObservationID == "" && p.Viewport == (api.DesignViewport{}) {
		p.Viewport = api.DesignViewport{Width: 1280, Height: 820}
	}
	v := p.Viewport
	// 限制位图内存及 PNG 的 Base64 帧大小，同时容纳竖屏和横屏。
	if v != (api.DesignViewport{}) && (v.Width < 1 || v.Height < 1 || v.Width > 4096 || v.Height > 4096 || v.Width*v.Height > 2560*1440) {
		return fmt.Errorf("%w: 视口单边须为 1 到 4096 像素，总面积不能超过 2560×1440", ErrInvalid)
	}
	return nil
}

func (m *Manager) acquire(p api.DesignObserveParams, rec catalog.Record) (*session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, ErrUnavailable
	}
	if p.ObservationID != "" {
		s := m.sessions[p.ObservationID]
		if s == nil || s.dir != rec.Dir || s.target.ID != p.ID || s.target.Revision != p.Revision ||
			(p.Page != "" && p.Page != s.target.Page) ||
			(p.Viewport != (api.DesignViewport{}) && p.Viewport != s.target.Viewport) {
			return nil, ErrExpired
		}
		// 回收路径持有会话锁后再摘除映射，此处不能持有全局锁等待。
		if !s.mu.TryLock() {
			return nil, fmt.Errorf("%w: 该观察会话正忙，请稍后重试", ErrUnavailable)
		}
		return s, nil
	}
	if len(m.sessions) >= maxSessions {
		return nil, fmt.Errorf("%w: 同时最多观察 %d 个页面，请复用 observationId", ErrUnavailable, maxSessions)
	}
	s := &session{id: rand.Text(), dir: rec.Dir, target: p}
	s.mu.Lock()
	m.sessions[s.id] = s
	m.wg.Add(1)
	s.timer = time.AfterFunc(lifetime, func() { m.release(s) })
	return s, nil
}

func generation(st preview.Status) int64 {
	if st.ServingMode == preview.ModeLive {
		return st.SourceGeneration
	}
	return st.ArtifactGeneration
}

func (m *Manager) open(ctx context.Context, s *session, rec catalog.Record) error {
	p := s.target
	res, err := m.preview.Open(ctx, rec, preview.OpenOptions{Revision: p.Revision, LeaseOwner: "observe:" + s.id, Offline: p.Offline})
	if err != nil {
		return err
	}
	s.lease, s.status = res.LeaseID, res.Status
	st := s.status
	if st.ServingMode == preview.ModeStatus || (st.ServingMode == preview.ModeStatic && st.ArtifactStale) {
		return fmt.Errorf("%w: 仅有诊断页或过期产物，无法确认渲染修订，请检查构建诊断", ErrUnavailable)
	}
	target := st.URL + strings.TrimPrefix(p.Page, "/")
	s.page, err = browser.OpenDesignPage(ctx, st.Origin, target, p.Viewport.Width, p.Viewport.Height, st.ServingMode == preview.ModeLive)
	return err
}

func (m *Manager) check(ctx context.Context, s *session) (string, error) {
	p := s.target
	rec, err := m.store.Info(ctx, p.WorkspacePath, p.ID)
	if err != nil {
		return "", err
	}
	st, err := m.preview.Status(ctx, rec, p.Revision)
	if err != nil {
		return "", err
	}
	// HMR 可能保留 loaderId，单靠浏览器无法判断源码代次是否已经切换。
	if st.Origin != s.status.Origin || st.Revision != s.status.Revision || st.ServingMode != s.status.ServingMode ||
		st.DevURL != s.status.DevURL || generation(st) != generation(s.status) ||
		(st.ServingMode == preview.ModeStatic && st.ArtifactStale) {
		return "", ErrExpired
	}
	return s.page.URL(ctx)
}

func (m *Manager) run(ctx context.Context, p api.DesignObserveParams, action func(context.Context, *browser.DesignPage) error) (result api.DesignObservation, err error) {
	if err = normalize(&p); err != nil {
		return
	}
	rec, err := m.store.Info(ctx, p.WorkspacePath, p.ID)
	if err != nil {
		return
	}
	s, err := m.acquire(p, rec)
	if err != nil {
		return
	}
	defer s.mu.Unlock()
	defer func() {
		// 初次失败没有可交还的会话标识。已定位的页面只在参数可纠正时继续复用。
		if err != nil && (p.ObservationID == "" || !errors.Is(err, ErrInvalid)) {
			m.removeLocked(s)
		}
	}()
	if s.page == nil {
		start, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		if err = m.open(start, s, rec); err != nil {
			return
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err = m.check(ctx, s); err != nil {
		return
	}
	// 点击触发整页导航时，旧执行上下文可能先于动作回执销毁，优先返回重新定位提示。
	actionErr := action(ctx, s.page)
	current, err := m.check(ctx, s)
	if err != nil {
		return
	}
	if actionErr != nil {
		return api.DesignObservation{}, actionErr
	}
	return api.DesignObservation{
		ObservationID: s.id, ID: p.ID, Revision: s.status.Revision, Historical: s.status.Historical,
		ServingMode: s.status.ServingMode, RenderedGeneration: generation(s.status), Page: s.target.Page, URL: current, Viewport: s.target.Viewport,
		StateNote: "独立观察页，弹窗、输入和滚动状态与用户标签互不同步。",
	}, nil
}

func (m *Manager) Screenshot(ctx context.Context, p api.DesignObserveParams) (res api.DesignScreenshotResult, err error) {
	res.DesignObservation, err = m.run(ctx, p, func(ctx context.Context, page *browser.DesignPage) error {
		res.MediaType = "image/png"
		data, err := page.Screenshot(ctx)
		res.DataBase64 = data
		return err
	})
	return
}
