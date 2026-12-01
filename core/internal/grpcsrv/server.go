// Package grpcsrv hosts the panel's inbound gRPC surface — the one
// agents dial to reach ControlService (Heartbeat, ReportEvents). All
// other panel endpoints remain on the HTTP router; this package is
// deliberately scoped so gRPC does not leak into the rest of core.
//
// The server is optional: when Config.GRPCListen is empty the whole
// subsystem is skipped, keeping deployments that haven't migrated to
// the new agent unaffected.
//
// TLS is off by default; callers opt in via WithTLSConfig. Running
// without TLS is acceptable only on a trusted network (dev loopback,
// private service mesh). Production deployments pass a *tls.Config
// built from the panel's CA-signed cert and a ClientCAs pool of the
// panel root CA so only agents holding a CA-signed client cert can
// reach ControlService.
package grpcsrv

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"runtime"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
)

// Server wraps a grpc.Server with lifecycle management tied to the
// panel's main process. It is safe to construct without starting and
// to stop before Start has completed — the goroutine model matches
// http.Server.
type Server struct {
	listen   string
	listener net.Listener
	logger   *slog.Logger
	grpc     *grpc.Server
}

// Option mutates the server's construction knobs. Keep new options
// small and single-purpose; this is not a general plugin surface.
type Option func(*serverOpts)

type serverOpts struct {
	tlsConfig         *tls.Config
	listener          net.Listener
	unaryInterceptors []grpc.UnaryServerInterceptor
}

// WithTLSConfig configures the server for mTLS. The supplied config
// MUST set Certificates (the panel's server cert + key) and typically
// sets ClientAuth=tls.RequireAndVerifyClientCert with ClientCAs
// populated so only CA-signed agent certs are accepted.
func WithTLSConfig(cfg *tls.Config) Option {
	return func(o *serverOpts) { o.tlsConfig = cfg }
}

// WithListener makes Start serve on an already-created listener.
// Production callers normally let Start bind the configured address;
// tests use this to exercise lifecycle and RPC behavior without
// depending on the host network namespace.
func WithListener(listener net.Listener) Option {
	return func(o *serverOpts) {
		if listener != nil {
			o.listener = listener
		}
	}
}

func WithUnaryInterceptor(interceptor grpc.UnaryServerInterceptor) Option {
	return func(o *serverOpts) {
		if interceptor != nil {
			o.unaryInterceptors = append(o.unaryInterceptors, interceptor)
		}
	}
}

// NewServer builds a gRPC server that will listen on addr. Register
// services on the returned *grpc.Server (via GRPC()) before calling
// Start. Interceptors are attached automatically.
//
// When a TLS config is supplied via WithTLSConfig it is validated to
// require and verify client certs. Callers that genuinely want a
// server-auth-only TLS endpoint (uncommon — this server only speaks to
// mutually-authenticated agents) must construct the grpc.Server
// directly; we refuse to install a config that would silently accept
// anonymous clients.
func NewServer(addr string, logger *slog.Logger, opts ...Option) (*Server, error) {
	if addr == "" {
		return nil, errors.New("grpcsrv: listen address is required")
	}
	if logger == nil {
		return nil, errors.New("grpcsrv: logger is required")
	}
	o := &serverOpts{}
	for _, apply := range opts {
		apply(o)
	}
	// Recovery runs first so it wraps every other interceptor and handler.
	unaryInterceptors := append([]grpc.UnaryServerInterceptor{
		recoveryUnaryInterceptor(logger),
		loggingUnaryInterceptor(logger),
	}, o.unaryInterceptors...)
	grpcOpts := []grpc.ServerOption{
		grpc.ChainUnaryInterceptor(unaryInterceptors...),
		grpc.ChainStreamInterceptor(recoveryStreamInterceptor(logger)),
	}
	if o.tlsConfig != nil {
		if o.tlsConfig.ClientAuth < tls.RequireAndVerifyClientCert {
			return nil, errors.New("grpcsrv: TLSConfig.ClientAuth must be RequireAndVerifyClientCert — this server only speaks mTLS")
		}
		if o.tlsConfig.ClientCAs == nil {
			return nil, errors.New("grpcsrv: TLSConfig.ClientCAs is required when ClientAuth verifies client certs")
		}
		grpcOpts = append(grpcOpts, grpc.Creds(credentials.NewTLS(o.tlsConfig)))
	}
	s := grpc.NewServer(grpcOpts...)
	return &Server{listen: addr, listener: o.listener, logger: logger, grpc: s}, nil
}

// GRPC returns the underlying *grpc.Server so callers can register
// services. Must be called before Start.
func (s *Server) GRPC() *grpc.Server { return s.grpc }

// Start binds to the configured address and begins serving in a
// goroutine. Errors from the underlying Serve call arrive on the
// returned channel (one send on failure, then close; close on
// graceful stop). Also returns the actually-bound address, which
// differs from the configured one when port 0 was requested (unit
// tests with OS-assigned ports rely on this).
//
// The caller is expected to select on the channel in tandem with the
// process's shutdown signal so that bind failures surface promptly
// instead of hiding in a detached goroutine.
func (s *Server) Start() (net.Addr, <-chan error, error) {
	lis := s.listener
	if lis == nil {
		var err error
		lis, err = net.Listen("tcp", s.listen)
		if err != nil {
			return nil, nil, fmt.Errorf("grpcsrv: listen on %q: %w", s.listen, err)
		}
	}
	errCh := make(chan error, 1)
	go func() {
		defer close(errCh)
		s.logger.Info("grpc server listening", "addr", lis.Addr().String())
		if err := s.grpc.Serve(lis); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			errCh <- err
		}
	}()
	return lis.Addr(), errCh, nil
}

// Stop performs a graceful stop: in-flight RPCs are allowed to finish
// before Serve returns. Returns nil if the server was never started.
func (s *Server) Stop(ctx context.Context) error {
	if s.grpc == nil {
		return nil
	}
	stopped := make(chan struct{})
	go func() {
		s.grpc.GracefulStop()
		close(stopped)
	}()
	select {
	case <-stopped:
		return nil
	case <-ctx.Done():
		s.grpc.Stop()
		return ctx.Err()
	}
}

// loggingUnaryInterceptor emits one line per RPC with method name,
// gRPC status code, and duration. Intentionally minimal — more
// detailed observability (metrics, tracing) is a separate concern
// bolted on via additional interceptors.
func loggingUnaryInterceptor(logger *slog.Logger) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		resp, err := handler(ctx, req)
		if err != nil {
			logger.Warn("grpc call failed",
				"method", info.FullMethod,
				"error", err,
			)
		} else {
			logger.Debug("grpc call ok", "method", info.FullMethod)
		}
		return resp, err
	}
}

// recoveryUnaryInterceptor and recoveryStreamInterceptor turn a panic in
// an RPC into codes.Internal. gRPC runs each handler in its own
// goroutine, where an unrecovered panic ends the whole panel process,
// HTTP included.
func recoveryUnaryInterceptor(logger *slog.Logger) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp any, err error) {
		defer recoverHandlerPanic(logger, info.FullMethod, &err)
		return handler(ctx, req)
	}
}

func recoveryStreamInterceptor(logger *slog.Logger) grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) (err error) {
		defer recoverHandlerPanic(logger, info.FullMethod, &err)
		return handler(srv, ss)
	}
}

// recoverHandlerPanic must be deferred directly for recover to work.
func recoverHandlerPanic(logger *slog.Logger, method string, err *error) {
	if recover() == nil {
		return
	}
	*err = status.Error(codes.Internal, "internal error")
	// Panic values can carry agent-supplied data or credentials, and raw
	// runtime stacks include argument values. Log call sites only.
	logger.Error("panic in gRPC handler", "method", method, "stack", handlerPanicStack())
}

func handlerPanicStack() string {
	var pcs [64]uintptr
	n := runtime.Callers(2, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	var stack strings.Builder
	for {
		frame, more := frames.Next()
		fmt.Fprintf(&stack, "%s\n\t%s:%d\n", frame.Function, frame.File, frame.Line)
		if !more {
			return stack.String()
		}
	}
}
