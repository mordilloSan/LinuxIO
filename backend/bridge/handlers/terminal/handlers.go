package terminal

import (
	"context"
	"net"

	"github.com/mordilloSan/LinuxIO/backend/bridge/apischema"
	"github.com/mordilloSan/LinuxIO/backend/bridge/internal/bridgeipc"
	"github.com/mordilloSan/LinuxIO/backend/bridge/internal/runtime"
)

var Routes = routeBindings(runtime.Runtime{}).Routes()

func routeBindings(rt runtime.Runtime) apischema.BindingSet {
	// The shells this sign-in's Terminal pages have named, which outlive
	// their streams. One bridge serves one sign-in, so they are one user's.
	kept := newShells()
	return apischema.Bindings(
		apischema.Call[apischema.ContainerIDRequest, []string]("terminal.list_shells", apischema.Privileged()).Handle(handleListShells),
		apischema.DuplexRoute[apischema.TerminalOpenRequest, apischema.NoResponse]("terminal.open", apischema.NoEndpoint()).Duplex(
			func(ctx context.Context, stream net.Conn, req apischema.TerminalOpenRequest) error {
				if req.ID != "" {
					return kept.open(ctx, rt, stream, req)
				}
				return HandleTerminalSession(ctx, rt, stream, req)
			},
		),
		apischema.DuplexRoute[apischema.ContainerOpenRequest, apischema.NoResponse]("container.open", apischema.NoEndpoint(), apischema.Privileged()).Duplex(
			func(ctx context.Context, stream net.Conn, req apischema.ContainerOpenRequest) error {
				return HandleContainerTerminalSession(ctx, rt, stream, req)
			},
		),
	)
}

// RegisterHandlers registers all terminal handlers with the global registry
func RegisterHandlers(rt runtime.Runtime, router *bridgeipc.Router) {
	routeBindings(rt).Register(router)
}

func handleListShells(ctx context.Context, req apischema.ContainerIDRequest) ([]string, error) {
	if req.ContainerID == "" {
		return []string{}, nil
	}
	return ListContainerShells(ctx, req.ContainerID)
}
