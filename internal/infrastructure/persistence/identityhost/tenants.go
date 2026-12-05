package identityhost

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/domainry/domainry-foundation/schemaownership"
	identity "github.com/domainry/domainry-identity-sdk"
	identitymodulehost "github.com/domainry/domainry-identity-sdk/modulehost"
	ormquery "github.com/domainry/domainry-orm/query"
	"github.com/domainry/domainry-orm/schema"
)

const tenantTable = "tenants"

func SchemaOwnership() []schemaownership.Table {
	return []schemaownership.Table{{
		Name: tenantTable, Owner: "delivery-host", Kind: schemaownership.KindEntity, TenantScope: schemaownership.ScopeTenant,
		RetentionClass: schemaownership.RetentionProduct, PrimaryKey: []string{"id"}, EntityIDColumn: "tenant_id", EntityIDPrefix: "tenant", BusinessKey: []string{"tenant_id"},
		BoundedQueryPath: "exact tenant identity", DeletionPolicy: "standalone tenant deletion removes the tenant and its Delivery data",
	}}
}

type Tenants struct {
	db         *sql.DB
	renderer   ormquery.Renderer
	migrations identitymodulehost.MigrationRegistrar
}

func NewDatabaseHandle(ctx context.Context, database *sql.DB, driver string, renderer ormquery.Renderer, migrations identitymodulehost.MigrationRegistrar) (identity.DatabaseHandle, error) {
	if database == nil || renderer == nil || migrations == nil || driver == "" {
		return identity.DatabaseHandle{}, fmt.Errorf("external identity requires the standalone Delivery database host")
	}
	tenants := &Tenants{db: database, renderer: renderer, migrations: migrations}
	if err := tenants.prepare(ctx); err != nil {
		return identity.DatabaseHandle{}, err
	}
	return identity.DatabaseHandle{
		Pool: database, Driver: driver, ModuleMigrations: migrations, ExternalTenants: tenants,
	}, nil
}

func (host *Tenants) prepare(ctx context.Context) error {
	statement, arguments, err := tenantTableDDL(host.renderer)
	if err != nil {
		return err
	}
	if len(arguments) != 0 {
		return fmt.Errorf("Delivery Tenant schema must not contain bound DDL values")
	}
	return host.migrations.ApplyOwnedMigrations(ctx, "delivery_host", []identitymodulehost.SchemaMigration{{
		Version: 1, Name: "personal_tenants", Statements: []string{statement},
	}})
}

func tenantTableDDL(renderer ormquery.Renderer) (string, []any, error) {
	return schema.NewTableWithRequiredColumns(renderer, tenantTable, schema.Column("id", schema.BigInt()).NotNull().AutoIncrement()).Columns(
		schema.Column("tenant_id", schema.TextKey(191)).NotNull(),
		schema.Column("owner_user_id", schema.TextKey(191)).NotNull(),
		schema.Column("name", schema.Text()).NotNull(),
		schema.Column("active", schema.Boolean()).NotNull(),
	).PrimaryKey("id").Unique("tenant_id").Build()
}

func (host *Tenants) RunExternalTenantTransaction(ctx context.Context, apply func(context.Context, identity.EmbeddedTransaction) error) error {
	if apply == nil {
		return fmt.Errorf("Tenant transaction callback is required")
	}
	transaction, err := host.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = transaction.Rollback() }()
	if err := apply(ctx, identity.EmbeddedTransaction{Executor: transaction}); err != nil {
		return err
	}
	return transaction.Commit()
}

func (host *Tenants) CreateExternalTenant(ctx context.Context, request identity.ExternalTenantCreate, transaction identity.EmbeddedTransaction) error {
	if request.TenantID == "" || request.UserID == "" || transaction.Executor == nil {
		return fmt.Errorf("verified Tenant owner and transaction are required")
	}
	statement, arguments, err := ormquery.NewInsertBuilder(host.renderer, tenantTable).
		Columns("tenant_id", "owner_user_id", "name", "active").
		Values(request.TenantID, request.UserID, request.Name, true).Build()
	if err != nil {
		return err
	}
	_, err = transaction.Executor.ExecContext(ctx, statement, arguments...)
	return err
}

func (*Tenants) InitializeExternalTenantApplication(_ context.Context, request identity.ExternalTenantCreate, _ identity.EmbeddedTransaction) error {
	if len(request.ApplicationBootstrap) != 0 {
		return fmt.Errorf("Delivery does not support external Tenant bootstrap data")
	}
	return nil
}

func (host *Tenants) ExternalTenantActive(ctx context.Context, tenantID string) (bool, error) {
	statement, arguments, err := ormquery.NewSelectBuilder(host.renderer, tenantTable).
		Columns("active").Where(ormquery.Equal("tenant_id", tenantID)).Build()
	if err != nil {
		return false, err
	}
	var active bool
	err = host.db.QueryRowContext(ctx, statement, arguments...).Scan(&active)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return active, err
}

var _ identity.ExternalTenantHost = (*Tenants)(nil)
