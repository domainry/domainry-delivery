package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	actioncontract "github.com/domainry/domainry-foundation/action"
	"github.com/domainry/domainry-foundation/logging"
	"github.com/domainry/domainry-foundation/modulehttp"
	"github.com/domainry/domainry-foundation/processhost"
	bridgemodule "github.com/domainry/domainry-identity-bridge/module"
	identityprincipal "github.com/domainry/domainry-identity-sdk/authorization/principal"
	identityhttpmiddleware "github.com/domainry/domainry-identity-sdk/httpmiddleware"
	monitoringsdk "github.com/domainry/domainry-monitoring-sdk"
	monitoringcontract "github.com/domainry/domainry-monitoring-sdk/contract"
	monitoringmodulehost "github.com/domainry/domainry-monitoring-sdk/modulehost"
	monitoringopenmetrics "github.com/domainry/domainry-monitoring-sdk/openmetrics"
	monitoringtargethttp "github.com/domainry/domainry-monitoring-sdk/targethttp"

	deliverysaas "github.com/domainry/domainry-delivery/internal/assembly/saas"
	httpapi "github.com/domainry/domainry-delivery/internal/transport/http"
)

func main() {
	if run() != nil {
		os.Exit(1)
	}
}

func run() (runErr error) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	serviceVersion := env("DELIVERY_SERVICE_VERSION", "dev")
	observability, err := processhost.Open(ctx, processhost.Config{ServiceName: "domainry-delivery", ServiceVersion: serviceVersion})
	if err != nil {
		return err
	}
	started := false
	startupFailure := logging.Failure{Stage: "application_initialize", Dependency: "delivery_database"}
	defer func() {
		if !started && runErr != nil {
			observability.StartFailed(context.Background(), runErr, startupFailure)
			runErr = errors.Join(runErr, observability.Close(context.Background(), nil))
			return
		}
		runErr = observability.Finish(context.Background(), nil, runErr)
	}()
	databaseDriver := env("DELIVERY_DB_DRIVER", "sqlite")
	applicationRuntime, err := deliverysaas.Open(ctx, deliverysaas.DatabaseConfig{
		Driver: databaseDriver, MySQLDSN: os.Getenv("DELIVERY_MYSQL_DSN"), SQLitePath: env("DELIVERY_DB", "data/domainry-delivery.db"),
	})
	if err != nil {
		return err
	}
	defer func() { _ = applicationRuntime.Close() }()
	runtimeID := env("DELIVERY_RUNTIME_ID", "domainry-delivery-dev")
	monitoringProvider := applicationRuntime.MonitoringProvider()
	if monitoringProvider == nil {
		return fmt.Errorf("Delivery standalone monitoring provider is required")
	}
	monitoringHost := standaloneMonitoringHost{
		identity: monitoringcontract.Identity{ServiceName: "domainry-delivery", ServiceVersion: serviceVersion},
		provider: monitoringProvider,
	}
	if err := observability.RegisterMetricsProvider(processhost.MetricsProviderFunc(func(metricsCtx context.Context, writer io.Writer) error {
		return monitoringopenmetrics.WriteHost(metricsCtx, writer, runtimeID, monitoringHost)
	})); err != nil {
		return err
	}
	monitoringTarget, err := monitoringtargethttp.New(monitoringtargethttp.Config{
		Application: monitoringsdk.ApplicationRef{RuntimeID: runtimeID}, Host: monitoringHost, Token: strings.TrimSpace(os.Getenv("DELIVERY_OPERATIONS_ACCESS_TOKEN")),
	})
	if err != nil {
		return err
	}

	service := applicationRuntime.Service
	deliveryHandler := httpapi.New(service, runtimeID)
	serverAddr := env("DELIVERY_ADDR", "127.0.0.1:8096")
	startupFailure = logging.Failure{Stage: "identity_initialize", Dependency: "identity"}
	authenticatedHandler, identityRoutes, closeIdentity, _, err := authenticatedDeliveryHandler(ctx, serverAddr, applicationRuntime, deliveryHandler)
	if err != nil {
		return err
	}
	defer closeIdentity()
	server := &http.Server{
		Addr:              serverAddr,
		Handler:           deliveryHTTPHandler(publicDeliveryRoutes(deliveryHandler, authenticatedHandler, identityRoutes), monitoringTarget.Routes(), observability),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	startupFailure = logging.Failure{Stage: "listener_bind", Dependency: "public_listener"}
	listener, err := net.Listen("tcp", serverAddr)
	if err != nil {
		return err
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(listener) }()
	started = true
	observability.Started(ctx, map[string]any{"listener_group": "public", "database_driver": databaseDriver})
	select {
	case err := <-serveErr:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		observability.Stopping(context.Background(), map[string]any{"reason": "signal"})
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return server.Shutdown(shutdownCtx)
	}
}

type standaloneMonitoringHost struct {
	identity monitoringcontract.Identity
	provider monitoringmodulehost.Provider
}

func (host standaloneMonitoringHost) Identity() monitoringcontract.Identity { return host.identity }

func (host standaloneMonitoringHost) Providers() []monitoringmodulehost.Provider {
	return []monitoringmodulehost.Provider{host.provider}
}

func deliveryHTTPHandler(public, operations http.Handler, observability *processhost.Host) http.Handler {
	if public == nil {
		public = http.NotFoundHandler()
	}
	if operations == nil {
		operations = http.NotFoundHandler()
	}
	if observability != nil {
		public = observability.Handler("public", public)
		operations = observability.Handler("ops", operations)
	}
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/metrics", monitoringsdk.InternalDescriptorPath, monitoringsdk.InternalSnapshotPath:
			operations.ServeHTTP(response, request)
		default:
			public.ServeHTTP(response, request)
		}
	})
}

func authenticatedDeliveryHandler(ctx context.Context, serverAddr string, applicationRuntime *deliverysaas.Application, handler http.Handler) (http.Handler, map[string]http.Handler, func(), bool, error) {
	development, enabled, err := developmentIdentityFromEnvironment(serverAddr)
	if err != nil {
		return nil, nil, func() {}, false, err
	}
	if enabled {
		return development.Authenticate(handler), nil, func() {}, true, nil
	}
	external, err := applicationRuntime.OpenExternalIdentity(ctx, bridgemodule.ConfigPathFromEnvironment())
	if err != nil {
		return nil, nil, func() {}, false, err
	}
	identityBinding := external.Binding
	authenticator, err := identityprincipal.NewAuthenticator(identityBinding, identityprincipal.Options{})
	if err != nil {
		_ = identityBinding.Close(context.Background())
		return nil, nil, func() {}, false, err
	}
	identityMiddleware, err := identityhttpmiddleware.New(
		authenticator,
		identityhttpmiddleware.WithAuthorization(identityBinding.Authorization()),
		identityhttpmiddleware.WithBindingCredential(identityBinding),
	)
	if err != nil {
		_ = identityBinding.Close(context.Background())
		return nil, nil, func() {}, false, err
	}
	provider, ok := identityBinding.(modulehttp.Provider)
	if !ok {
		_ = identityBinding.Close(context.Background())
		return nil, nil, func() {}, false, errors.New("external Identity HTTP adapter is required")
	}
	identityRoutes, err := externalIdentityRoutes(provider, identityMiddleware)
	if err != nil {
		_ = identityBinding.Close(context.Background())
		return nil, nil, func() {}, false, err
	}
	closeIdentity := func() { _ = identityBinding.Close(context.Background()) }
	return identityMiddleware.Authenticate(handler), identityRoutes, closeIdentity, false, nil
}

func externalIdentityRoutes(provider modulehttp.Provider, middleware *identityhttpmiddleware.Middleware) (map[string]http.Handler, error) {
	result := map[string]http.Handler{}
	for _, adapter := range provider.HTTPAdapters() {
		if err := modulehttp.ValidateAdapter(adapter); err != nil {
			return nil, err
		}
		for _, route := range adapter.Routes() {
			pattern := route.Pattern()
			if pattern == "" || result[pattern] != nil {
				return nil, errors.New("external Identity route is invalid or duplicated")
			}
			switch route.Action.Authorization.Strategy {
			case actioncontract.AuthorizationAnonymous:
				result[pattern] = adapter.Handler()
			case actioncontract.AuthorizationAuthenticated:
				result[pattern] = middleware.Authenticate(adapter.Handler())
			default:
				return nil, errors.New("external Identity route has an unsupported authorization strategy")
			}
		}
	}
	return result, nil
}

func publicDeliveryRoutes(public, authenticated http.Handler, identityRoutes map[string]http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/healthz" || request.URL.Path == "/api/v1/delivery/descriptor" {
			public.ServeHTTP(writer, request)
			return
		}
		if identityRoute := identityRoutes[request.Method+" "+request.URL.Path]; identityRoute != nil {
			identityRoute.ServeHTTP(writer, request)
			return
		}
		authenticated.ServeHTTP(writer, request)
	})
}

func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func enabled(key string) bool {
	value := os.Getenv(key)
	return value == "1" || value == "true"
}
