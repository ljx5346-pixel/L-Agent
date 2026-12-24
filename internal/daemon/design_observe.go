package daemon

import (
	"context"
	"errors"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/design/observe"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/browser"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
)

func (s *designService) registerObserveRPC(r *rpc.Router) {
	rpc.Register(r, api.DesignInspect, func(ctx context.Context, _ *rpc.Conn, p api.DesignObserveParams) (api.DesignInspectResult, error) {
		return s.inspectDesign(ctx, p)
	})
	rpc.Register(r, api.DesignScreenshot, func(ctx context.Context, _ *rpc.Conn, p api.DesignObserveParams) (api.DesignScreenshotResult, error) {
		return s.screenshotDesign(ctx, p)
	})
	rpc.Register(r, api.DesignInteract, func(ctx context.Context, _ *rpc.Conn, p api.DesignInteractParams) (api.DesignObservation, error) {
		return s.interactDesign(ctx, p)
	})
}

func (s *designService) observer() (*observe.Manager, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.observe == nil || s.stopped {
		return nil, rpc.InternalError("设计观察服务尚未就绪")
	}
	return s.observe, nil
}

func (s *designService) inspectDesign(ctx context.Context, p api.DesignObserveParams) (api.DesignInspectResult, error) {
	mgr, err := s.observer()
	if err != nil {
		return api.DesignInspectResult{}, err
	}
	res, err := mgr.Inspect(ctx, p)
	return res, mapObserveError(err)
}

func (s *designService) screenshotDesign(ctx context.Context, p api.DesignObserveParams) (api.DesignScreenshotResult, error) {
	mgr, err := s.observer()
	if err != nil {
		return api.DesignScreenshotResult{}, err
	}
	res, err := mgr.Screenshot(ctx, p)
	return res, mapObserveError(err)
}

func (s *designService) interactDesign(ctx context.Context, p api.DesignInteractParams) (api.DesignObservation, error) {
	mgr, err := s.observer()
	if err != nil {
		return api.DesignObservation{}, err
	}
	res, err := mgr.Interact(ctx, p)
	return res, mapObserveError(err)
}

func mapObserveError(err error) error {
	switch {
	case errors.Is(err, observe.ErrInvalid):
		return rpc.InvalidParams(err.Error())
	case errors.Is(err, observe.ErrExpired), errors.Is(err, browser.ErrDesignReload):
		return rpc.NewError(api.ErrDesignConflict, err.Error())
	case errors.Is(err, observe.ErrUnavailable), browser.IsDeploymentError(err):
		return rpc.NewError(api.ErrDesignRuntimeUnavailable, err.Error())
	}
	return mapDesignPreviewError(err)
}
