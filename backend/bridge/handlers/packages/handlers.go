package packages

import (
	"context"
	"log/slog"

	"github.com/mordilloSan/LinuxIO/backend/bridge/apischema"
	"github.com/mordilloSan/LinuxIO/backend/bridge/internal/bridgeipc"
	"github.com/mordilloSan/LinuxIO/backend/bridge/internal/runtime"
)

var api = apischema.Bindings(
	apischema.Call[apischema.NoRequest, []apischema.Update]("updates.get_updates_basic", apischema.RetrySafe()).Handle(handleGetUpdatesBasic),
	apischema.Call[apischema.PackageIDRequest, apischema.Update]("updates.get_update_detail", apischema.RetrySafe()).Handle(handleGetUpdateDetail),
	apischema.Call[apischema.NoRequest, apischema.AutoUpdateState]("updates.get_auto_updates", apischema.RetrySafe()).Handle(handleGetAutoUpdates),
	apischema.Mutation("updates.set_auto_updates", handleSetAutoUpdates, apischema.Privileged()),
	apischema.Mutation("updates.apply_offline_updates", handleApplyOfflineUpdates, apischema.Privileged()),
	apischema.Mutation("updates.refresh_cache", handleRefreshUpdateCache, apischema.Privileged()),
	apischema.Call[apischema.NoRequest, []apischema.UpdateHistoryRow]("updates.get_update_history", apischema.RetrySafe()).Handle(handleGetUpdateHistory),
)

var Routes = func() []apischema.RouteSpec {
	var groups [][]apischema.RouteSpec
	for _, set := range bindingSets(runtime.Runtime{}) {
		groups = append(groups, set.Routes())
	}
	return apischema.CombineRoutes(groups...)
}()

// RegisterHandlers registers package + update handlers with the IPC router.
func RegisterHandlers(rt runtime.Runtime, router *bridgeipc.Router) {
	for _, set := range bindingSets(rt) {
		set.Register(router)
	}
}

func handleGetUpdatesBasic(ctx context.Context, _ apischema.NoRequest) ([]apischema.Update, error) {
	result, err := GetUpdatesBasic(ctx)
	return updatesToAPI(result), err
}

func handleGetUpdateDetail(ctx context.Context, req apischema.PackageIDRequest) (apischema.Update, error) {
	result, err := getSingleUpdateDetail(ctx, req.PackageID)
	if err != nil {
		return apischema.Update{}, err
	}
	return updateToAPI(*result), nil
}

func handleGetAutoUpdates(ctx context.Context, _ apischema.NoRequest) (apischema.AutoUpdateState, error) {
	return getAutoUpdates(ctx)
}

func handleSetAutoUpdates(ctx context.Context, req apischema.AutoUpdateOptions) (apischema.AutoUpdateState, error) {
	return setAutoUpdates(ctx, req)
}

func handleApplyOfflineUpdates(ctx context.Context, _ apischema.NoRequest) (apischema.OfflineUpdatesResponse, error) {
	return applyOfflineUpdates(ctx)
}

func handleRefreshUpdateCache(ctx context.Context, req apischema.RefreshCacheRequest) (apischema.RefreshCacheResult, error) {
	err := RefreshUpdateCache(ctx)
	// Nobody is waiting for a background refresh, so one that fails on a host
	// that is offline or has a broken source must not raise a failed job's
	// alert at every sign-in. A cancelled one ends as such.
	if err != nil && req.Background && ctx.Err() == nil {
		slog.Warn("background refresh of the package sources failed", "error", err)
		return apischema.RefreshCacheResult{RefreshError: err.Error()}, nil
	}
	if err != nil {
		return apischema.RefreshCacheResult{}, err
	}
	return apischema.RefreshCacheResult{OwnRepositoryError: checkOwnRepository(ctx)}, nil
}

func handleGetUpdateHistory(ctx context.Context, _ apischema.NoRequest) ([]apischema.UpdateHistoryRow, error) {
	return GetUpdateHistory(ctx)
}
