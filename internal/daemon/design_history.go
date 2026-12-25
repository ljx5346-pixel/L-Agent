package daemon

import (
	"context"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/design/catalog"
	"github.com/ljx5346-pixel/L-Agent/internal/design/history"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
)

func (s *designService) registerHistoryRPC(r *rpc.Router) {
	rpc.Register(r, api.DesignHistoryInfo, func(ctx context.Context, _ *rpc.Conn, p api.DesignInfoParams) (api.DesignHistoryDetail, error) {
		detail, err := s.history.Info(ctx, p.WorkspacePath, p.ID)
		if err != nil {
			return api.DesignHistoryDetail{}, mapDesignError(err)
		}
		result := api.DesignHistoryDetail{
			DesignDetail: toDesignInfo(detail.Record),
			Versions:     make([]api.DesignVersion, 0, len(detail.Versions)),
			Schemes:      make([]api.DesignScheme, 0, len(detail.Schemes)),
		}
		confirmations, confErr := s.history.Confirmations(ctx, detail.Record.WorkspacePath)
		if confErr != nil {
			s.logger.Warn("读取设计稿确认记录失败", "workspace", detail.Record.WorkspacePath, "err", confErr)
			confirmations = nil
		}
		for _, v := range detail.Versions {
			m := v.Manifest
			result.Versions = append(result.Versions, api.DesignVersion{
				Revision: m.Revision, Digest: v.Digest, SavedAt: v.SavedAt, Entry: m.Entry,
				Pages: append([]string{}, m.Pages...), Source: api.DesignSource(m.Source), HasArtifact: v.ArtifactDir != "",
			})
		}
		for _, scheme := range detail.Schemes {
			m := scheme.Manifest
			item := api.DesignScheme{ID: m.ID, Name: m.Name, Revision: m.Revision}
			if scheme.Origin.Kind == "fork" {
				origin := api.DesignSource(scheme.Origin)
				item.Origin = &origin
			}
			if confirmed, ok := confirmations[m.ID]; ok {
				item.Confirmed = toAPIConfirmed(confirmed)
			}
			result.Schemes = append(result.Schemes, item)
		}
		if confirmed, ok := confirmations[detail.Record.Manifest.ID]; ok {
			result.Confirmed = toAPIConfirmed(confirmed)
		}
		return result, nil
	})
	rpc.Register(r, api.DesignSnapshot, func(ctx context.Context, _ *rpc.Conn, p api.DesignSnapshotParams) (api.DesignDetail, error) {
		return historyResult(s.history.Snapshot(ctx, p.WorkspacePath, p.ID, p.ExpectedRevision))
	})
	rpc.Register(r, api.DesignRestore, func(ctx context.Context, _ *rpc.Conn, p api.DesignRestoreParams) (api.DesignDetail, error) {
		return historyResult(s.history.Restore(ctx, p.WorkspacePath, p.ID, p.ExpectedRevision, p.Revision))
	})
	rpc.Register(r, api.DesignFork, func(ctx context.Context, _ *rpc.Conn, p api.DesignForkParams) (api.DesignDetail, error) {
		return historyResult(s.history.Fork(ctx, p.WorkspacePath, p.ID, p.ExpectedRevision, p.Revision, p.Name))
	})
	rpc.Register(r, api.DesignConfirm, func(ctx context.Context, _ *rpc.Conn, p api.DesignConfirmParams) (api.DesignConfirmedInfo, error) {
		confirmed, err := s.history.Confirm(ctx, p.WorkspacePath, p.ID, p.ExpectedRevision, p.Revision)
		if err != nil {
			return api.DesignConfirmedInfo{}, mapDesignError(err)
		}
		return *toAPIConfirmed(confirmed), nil
	})
	rpc.Register(r, api.DesignConfirmedGet, func(ctx context.Context, _ *rpc.Conn, p api.DesignInfoParams) (api.DesignConfirmedDetail, error) {
		rec, err := s.store.Info(ctx, p.WorkspacePath, p.ID)
		if err != nil {
			return api.DesignConfirmedDetail{}, mapDesignError(err)
		}
		v, confirmed, err := s.history.ResolveConfirmed(ctx, p.WorkspacePath, p.ID)
		if err != nil {
			return api.DesignConfirmedDetail{}, mapDesignError(err)
		}
		return api.DesignConfirmedDetail{
			DesignConfirmedInfo: *toAPIConfirmed(confirmed),
			WorkspacePath:       rec.WorkspacePath,
			Entry:               v.Manifest.Entry,
			Pages:               append([]string{}, v.Manifest.Pages...),
			HasArtifact:         v.ArtifactDir != "",
		}, nil
	})
	rpc.Register(r, api.DesignUnconfirm, func(ctx context.Context, _ *rpc.Conn, p api.DesignInfoParams) (api.DesignUnconfirmResult, error) {
		confirmations, err := s.history.Confirmations(ctx, p.WorkspacePath)
		if err != nil {
			return api.DesignUnconfirmResult{}, mapDesignError(err)
		}
		_, wasConfirmed := confirmations[p.ID]
		if err := s.history.Unconfirm(ctx, p.WorkspacePath, p.ID); err != nil {
			return api.DesignUnconfirmResult{}, mapDesignError(err)
		}
		return api.DesignUnconfirmResult{
			SchemeID:     p.ID,
			WasConfirmed: wasConfirmed,
		}, nil
	})
}

func toAPIConfirmed(confirmed history.Confirmed) *api.DesignConfirmedInfo {
	return &api.DesignConfirmedInfo{
		SchemeID:    confirmed.SchemeID,
		Name:        confirmed.Name,
		Revision:    confirmed.Revision,
		Digest:      confirmed.Digest,
		ConfirmedAt: confirmed.ConfirmedAt,
	}
}

func historyResult(rec catalog.Record, err error) (api.DesignDetail, error) {
	if err != nil {
		return api.DesignDetail{}, mapDesignError(err)
	}
	return toDesignInfo(rec), nil
}
