package saas

import (
	"context"
	"fmt"
	"strings"

	"github.com/domainry/domainry-delivery/internal/application"
	"github.com/domainry/domainry-delivery/internal/infrastructure/attachmentstorage"
	deliverydb "github.com/domainry/domainry-delivery/internal/infrastructure/persistence/database"
	deliverymysql "github.com/domainry/domainry-delivery/internal/infrastructure/persistence/mysql"
	deliverysqlite "github.com/domainry/domainry-delivery/internal/infrastructure/persistence/sqlite"
	deliverymonitoring "github.com/domainry/domainry-delivery/internal/monitoring"
	monitoringmodulehost "github.com/domainry/domainry-monitoring-sdk/modulehost"
)

type DatabaseConfig struct {
	Driver     string
	MySQLDSN   string
	SQLitePath string
}

type Application struct {
	Service            *application.Service
	store              *deliverydb.Store
	monitoringProvider monitoringmodulehost.Provider
}

func Open(ctx context.Context, config DatabaseConfig) (*Application, error) {
	driver := strings.ToLower(strings.TrimSpace(config.Driver))
	var store *deliverydb.Store
	var err error
	switch driver {
	case "mysql":
		store, err = deliverymysql.Open(ctx, deliverymysql.Config{DSN: strings.TrimSpace(config.MySQLDSN)})
	case "sqlite":
		store, err = deliverysqlite.Open(strings.TrimSpace(config.SQLitePath))
	default:
		return nil, fmt.Errorf("unsupported DELIVERY_DB_DRIVER %q", config.Driver)
	}
	if err != nil {
		return nil, err
	}
	attachments, err := attachmentstorage.NewFromEnvironment(ctx)
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	provider, err := deliverymonitoring.NewProvider(store, "saas")
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	return &Application{Service: application.NewService(application.Ports{
		Products: store, Runs: store, Lifecycle: store, Conversations: store,
		Attachments: attachments, AttachmentRecords: store,
	}), store: store, monitoringProvider: provider}, nil
}

func (application *Application) MonitoringProvider() monitoringmodulehost.Provider {
	if application == nil {
		return nil
	}
	return application.monitoringProvider
}

func (application *Application) Close() error {
	if application == nil || application.store == nil {
		return nil
	}
	return application.store.Close()
}
