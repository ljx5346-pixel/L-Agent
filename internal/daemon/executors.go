package daemon

import (
	"context"
	"errors"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/core"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
)

// executorService 挂载下发器列表只读查询与下发器管理专用会话服务。
type executorService struct {
	d        *deps
	sessions *sessionService
	admin    *api.ExecutorAdminSessionService
	// selection 承载选型策略、任务档案与验收评价相关的 RPC 处理函数。
	selection *selectionService
}

func newExecutorService(d *deps, sessions *sessionService, selection *selectionService) Service {
	return &executorService{d: d, sessions: sessions, selection: selection}
}

func (*executorService) Name() string { return "executors" }

func (s *executorService) Start(context.Context) error {
	admin, err := api.NewExecutorAdminSessionService(api.ExecutorAdminSessionDeps{
		Config:    s.d.cfg,
		Executors: s.d.executors,
		Router:    s.sessions.routerInstance(),
		Publish:   s.d.bus.Publish,
	})
	if err != nil {
		return err
	}
	s.admin = admin
	return nil
}

func (s *executorService) Stop(context.Context) error {
	if s.admin != nil {
		s.admin.Close()
	}
	return nil
}

func (s *executorService) RegisterRPC(r *rpc.Router) {
	rpc.Register(r, api.ExecutorsList, func(ctx context.Context, _ *rpc.Conn, _ api.Empty) (api.ExecutorsListResult, error) {
		res, err := api.ListExecutors(ctx, s.d.executors)
		if err != nil {
			return api.ExecutorsListResult{}, mapStoreError(err)
		}
		return res, nil
	})
	rpc.Register(r, api.ExecutorsTierSetReadiness, func(ctx context.Context, _ *rpc.Conn, p api.ExecutorsTierSetReadinessParams) (api.ExecutorTierItem, error) {
		res, err := api.SetExecutorTierReadiness(ctx, s.d.executors, p)
		if err != nil {
			return api.ExecutorTierItem{}, mapStoreError(err)
		}
		return res, nil
	})
	rpc.Register(r, api.ExecutorsTierSave, func(ctx context.Context, c *rpc.Conn, p api.ExecutorsTierSaveParams) (api.ExecutorTierItem, error) {
		if err := requireUserWrite(c, "保存档位成本与配置"); err != nil {
			return api.ExecutorTierItem{}, err
		}
		res, err := api.SaveExecutorTier(ctx, s.d.executors, p)
		if err != nil {
			return api.ExecutorTierItem{}, mapStoreError(err)
		}
		return res, nil
	})
	rpc.Register(r, api.ExecutorsTierCostClear, func(ctx context.Context, c *rpc.Conn, p api.ExecutorsTierCostClearParams) (api.ExecutorTierItem, error) {
		if err := requireUserWrite(c, "清除档位成本覆盖"); err != nil {
			return api.ExecutorTierItem{}, err
		}
		res, err := api.ClearExecutorTierOverride(ctx, s.d.executors, p)
		if err != nil {
			return api.ExecutorTierItem{}, mapStoreError(err)
		}
		return res, nil
	})
	rpc.Register(r, api.ExecutorsTierDelete, func(ctx context.Context, _ *rpc.Conn, p api.ExecutorsTierDeleteParams) (api.Empty, error) {
		if err := api.DeleteExecutorTier(ctx, s.d.executors, p); err != nil {
			return api.Empty{}, mapStoreError(err)
		}
		return api.Empty{}, nil
	})
	rpc.Register(r, api.ExecutorsSessionGet, func(ctx context.Context, _ *rpc.Conn, p api.ExecutorsSessionGetParams) (api.ExecutorsSessionGetResult, error) {
		res, err := s.admin.Get(ctx, p)
		if err != nil {
			return api.ExecutorsSessionGetResult{}, mapStoreError(err)
		}
		return res, nil
	})
	rpc.Register(r, api.ExecutorsSessionSend, func(ctx context.Context, _ *rpc.Conn, p api.ExecutorsSessionSendParams) (api.ExecutorsSessionSendResult, error) {
		res, err := s.admin.Send(ctx, p)
		if err != nil {
			if errors.Is(err, core.ErrSessionRunning) {
				return api.ExecutorsSessionSendResult{}, rpc.SessionRunning(err.Error())
			}
			return api.ExecutorsSessionSendResult{}, mapStoreError(err)
		}
		return res, nil
	})
	rpc.Register(r, api.ExecutorsSessionCancel, func(_ context.Context, _ *rpc.Conn, p api.ExecutorsSessionCancelParams) (api.Empty, error) {
		if err := s.admin.Cancel(p); err != nil {
			return api.Empty{}, mapStoreError(err)
		}
		return api.Empty{}, nil
	})
	rpc.Register(r, api.ExecutorsSessionReset, func(ctx context.Context, _ *rpc.Conn, p api.ExecutorsSessionResetParams) (api.ExecutorsSessionGetResult, error) {
		res, err := s.admin.Reset(ctx, p)
		if err != nil {
			if errors.Is(err, core.ErrSessionRunning) {
				return api.ExecutorsSessionGetResult{}, rpc.SessionRunning(err.Error())
			}
			return api.ExecutorsSessionGetResult{}, mapStoreError(err)
		}
		return res, nil
	})
	// 选型策略、任务档案、榜单、评价修订、手动例外、重选与只读模拟由同一服务注册。
	if s.selection != nil {
		s.selection.registerRPC(r)
	}
}
