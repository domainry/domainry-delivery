package database

import (
	"fmt"

	"github.com/domainry/domainry-foundation/schemaownership"
	ormdialect "github.com/domainry/domainry-orm/dialect"
	ormmigration "github.com/domainry/domainry-orm/migration"
	ormschema "github.com/domainry/domainry-orm/schema"
)

const (
	TableProducts           = "products"
	TableProductRevisions   = "product_revisions"
	TableFeatures           = "features"
	TableFeatureRevisions   = "feature_revisions"
	TableRuns               = "runs"
	TableDeliveryUnits      = "units"
	TableTestCases          = "test_cases"
	TableQualityRuns        = "quality_runs"
	TableReleaseChecks      = "release_checks"
	TableReleases           = "releases"
	TableReleaseAttempts    = "release_attempts"
	TableActivity           = "activity"
	TableFeatureMessages    = "feature_messages"
	TableFeatureAttachments = "feature_attachments"
)

func baselineTables() []string {
	return []string{
		TableProducts, TableProductRevisions, TableFeatures, TableFeatureRevisions,
		TableRuns, TableDeliveryUnits, TableTestCases, TableQualityRuns,
		TableReleaseChecks, TableReleases, TableReleaseAttempts, TableActivity, TableFeatureMessages, TableFeatureAttachments,
	}
}

func OwnedTables() []string {
	return schemaownership.Names(SchemaOwnership())
}

// SchemaOwnership classifies durable Delivery rows. Aggregate children keep
// their contextual natural key but do not pretend to own a public entity ID.
func SchemaOwnership() []schemaownership.Table {
	entity := func(name, idColumn, prefix, queryPath, deletion string) schemaownership.Table {
		return schemaownership.Table{
			Name: name, Owner: "delivery", Kind: schemaownership.KindEntity, WorkspaceScope: schemaownership.ScopeWorkspace,
			RetentionClass: schemaownership.RetentionProduct, PrimaryKey: []string{"id"}, EntityIDColumn: idColumn,
			EntityIDPrefix: prefix, BusinessKey: []string{idColumn}, BoundedQueryPath: queryPath, DeletionPolicy: deletion,
		}
	}
	dependent := func(name string, unique []string, queryPath, deletion string) schemaownership.Table {
		return schemaownership.Table{
			Name: name, Owner: "delivery", Kind: schemaownership.KindDependent, WorkspaceScope: schemaownership.ScopeWorkspace,
			RetentionClass: schemaownership.RetentionProduct, PrimaryKey: []string{"id"}, UniqueKey: unique,
			BoundedQueryPath: queryPath, DeletionPolicy: deletion,
		}
	}
	return []schemaownership.Table{
		entity(TableProducts, "product_id", "prod", "workspace product identity or bounded workspace list", "workspace deletion removes products"),
		dependent(TableProductRevisions, []string{"workspace_id", "product_id", "revision_number"}, "workspace product revision", "product deletion removes revision history"),
		entity(TableFeatures, "feature_id", "feat", "workspace product feature identity", "product deletion removes features"),
		dependent(TableFeatureRevisions, []string{"workspace_id", "product_id", "feature_id", "revision_number"}, "workspace feature revision", "feature deletion removes revision history"),
		entity(TableRuns, "run_id", "delrun", "workspace run identity or bounded workspace list", "workspace deletion removes delivery runs"),
		dependent(TableDeliveryUnits, []string{"workspace_id", "run_id", "unit_id"}, "workspace run components", "run deletion removes delivery units"),
		dependent(TableTestCases, []string{"workspace_id", "run_id", "test_case_id"}, "workspace run components", "run deletion removes test cases"),
		dependent(TableQualityRuns, []string{"workspace_id", "run_id", "quality_run_id"}, "workspace run components", "run deletion removes quality runs"),
		dependent(TableReleaseChecks, []string{"workspace_id", "run_id", "check_id"}, "workspace run components", "run deletion removes release checks"),
		dependent(TableReleases, []string{"workspace_id", "run_id", "release_id"}, "workspace run components", "run deletion removes release snapshots"),
		dependent(TableReleaseAttempts, []string{"workspace_id", "run_id", "release_id", "attempt_id"}, "bounded monitoring aggregate by terminal time", "run deletion removes deployment attempts"),
		dependent(TableActivity, []string{"workspace_id", "run_id", "event_id"}, "workspace run activity", "run deletion removes activity"),
		entity(TableFeatureMessages, "message_id", "delmsg", "workspace product feature message cursor", "workspace deletion removes archived feature messages"),
		entity(TableFeatureAttachments, "attachment_id", "delatt", "workspace product feature attachment identity", "workspace deletion removes attachment metadata and objects"),
	}
}

// SchemaStatements is the one physical baseline shared by Module and SaaS.
// Every DDL statement is rendered by domainry-orm; repositories never own
// handwritten SQL or dialect branches.
func SchemaStatements(driver string) ([]string, error) {
	renderer, err := ormdialect.ParseRenderer(driver, "", "")
	if err != nil {
		return nil, err
	}
	baseline, err := schemaStatements(driver, renderer)
	if err != nil {
		return nil, err
	}
	archive, err := archiveSchemaStatements(driver, renderer)
	return append(baseline, archive...), err
}

func archiveSchemaStatements(driver string, renderer baseSQLRenderer) ([]string, error) {
	named, err := deliveryRenderer(driver, renderer)
	if err != nil {
		return nil, err
	}
	message, arguments, err := ormschema.NewTableWithRequiredColumns(named, TableFeatureMessages, physicalID()).IfNotExists().Columns(
		requiredColumn("workspace_id", ormschema.TextKey(191)),
		requiredColumn("product_id", ormschema.TextKey(191)),
		requiredColumn("feature_id", ormschema.TextKey(191)),
		requiredColumn("message_id", ormschema.TextKey(191)),
		requiredColumn("conversation_id", ormschema.TextKey(191)),
		requiredColumn("turn_id", ormschema.TextKey(191)),
		requiredColumn("role", ormschema.TextKey(32)),
		requiredColumn("text", ormschema.LongText()),
		requiredColumn("attachment_ids_json", ormschema.Binary()),
		requiredColumn("created_by", ormschema.TextKey(191)),
		requiredColumn("device_id", ormschema.TextKey(191)),
		requiredColumn("created_at", ormschema.BigInt()),
	).PrimaryKey("id").Unique("message_id").Unique("workspace_id", "product_id", "feature_id", "message_id").Build()
	if err != nil || len(arguments) != 0 {
		return nil, fmt.Errorf("build Feature message table: %w", err)
	}
	attachment, attachmentArguments, err := ormschema.NewTableWithRequiredColumns(named, TableFeatureAttachments, physicalID()).IfNotExists().Columns(
		requiredColumn("workspace_id", ormschema.TextKey(191)),
		requiredColumn("product_id", ormschema.TextKey(191)),
		requiredColumn("feature_id", ormschema.TextKey(191)),
		requiredColumn("attachment_id", ormschema.TextKey(191)),
		requiredColumn("filename", ormschema.LongText()),
		requiredColumn("content_type", ormschema.TextKey(191)),
		requiredColumn("bytes", ormschema.BigInt()),
		requiredColumn("sha256", ormschema.TextKey(64)),
		requiredColumn("content_ref", ormschema.LongText()),
		requiredColumn("active", ormschema.Boolean()),
		requiredColumn("revision", ormschema.BigInt()),
		requiredColumn("remove_client_id", ormschema.TextKey(191)),
		requiredColumn("remove_device_id", ormschema.TextKey(191)),
		requiredColumn("created_by", ormschema.TextKey(191)),
		requiredColumn("device_id", ormschema.TextKey(191)),
		requiredColumn("created_at", ormschema.BigInt()),
	).PrimaryKey("id").Unique("attachment_id").Unique("workspace_id", "product_id", "feature_id", "attachment_id").Build()
	if err != nil || len(attachmentArguments) != 0 {
		return nil, fmt.Errorf("build Feature attachment table: %w", err)
	}
	return []string{message, attachment}, nil
}

func schemaStatements(driver string, renderer baseSQLRenderer) ([]string, error) {
	named, err := deliveryRenderer(driver, renderer)
	if err != nil {
		return nil, err
	}
	profile, err := deliveryProfile(driver)
	if err != nil {
		return nil, err
	}
	tables := []struct {
		name    string
		builder *ormschema.TableBuilder
	}{
		{name: TableProducts, builder: productsTable(named)},
		{name: TableProductRevisions, builder: productRevisionsTable(named)},
		{name: TableFeatures, builder: featuresTable(named)},
		{name: TableFeatureRevisions, builder: featureRevisionsTable(named)},
		{name: TableRuns, builder: runsTable(named)},
		{name: TableDeliveryUnits, builder: componentTable(named, TableDeliveryUnits, "unit_id")},
		{name: TableTestCases, builder: componentTable(named, TableTestCases, "test_case_id")},
		{name: TableQualityRuns, builder: componentTable(named, TableQualityRuns, "quality_run_id")},
		{name: TableReleaseChecks, builder: componentTable(named, TableReleaseChecks, "check_id")},
		{name: TableReleases, builder: releasesTable(named)},
		{name: TableReleaseAttempts, builder: releaseAttemptsTable(named)},
		{name: TableActivity, builder: componentTable(named, TableActivity, "event_id")},
	}
	statements := make([]string, 0, len(tables)+3)
	for _, table := range tables {
		statement, arguments, buildErr := table.builder.Build()
		if buildErr != nil {
			return nil, fmt.Errorf("build Delivery table %s: %w", table.name, buildErr)
		}
		if len(arguments) != 0 {
			return nil, fmt.Errorf("Delivery table %s unexpectedly contains bound DDL values", table.name)
		}
		statements = append(statements, statement)
	}
	for _, index := range []struct {
		name    string
		table   string
		columns []string
	}{
		{name: "products_updated", table: TableProducts, columns: []string{"workspace_id", "updated_at", "product_id"}},
		{name: "features_queue", table: TableFeatures, columns: []string{"workspace_id", "product_id", "status", "delivery_sequence"}},
		{name: "runs_product_stage", table: TableRuns, columns: []string{"workspace_id", "product_id", "stage", "updated_at"}},
		{name: "releases_monitoring", table: TableReleases, columns: []string{"status", "status_at"}},
		{name: "release_attempts_monitoring", table: TableReleaseAttempts, columns: []string{"resolved_at", "outcome"}},
	} {
		builder := profile.ApplyCreateIndex(ormschema.NewIndex(named, index.name, index.table).Columns(index.columns...))
		statement, arguments, buildErr := builder.Build()
		if buildErr != nil {
			return nil, fmt.Errorf("build Delivery index %s: %w", index.name, buildErr)
		}
		if len(arguments) != 0 {
			return nil, fmt.Errorf("Delivery index %s unexpectedly contains bound DDL values", index.name)
		}
		statements = append(statements, statement)
	}
	return statements, nil
}

func productsTable(renderer ormschema.Renderer) *ormschema.TableBuilder {
	return ormschema.NewTableWithRequiredColumns(renderer, TableProducts, physicalID()).IfNotExists().Columns(
		requiredColumn("workspace_id", ormschema.TextKey(191)),
		requiredColumn("product_id", ormschema.TextKey(191)),
		requiredColumn("name", ormschema.LongText()),
		requiredColumn("code", ormschema.TextKey(191)),
		requiredColumn("goal", ormschema.LongText()),
		requiredColumn("industry", ormschema.LongText()),
		requiredColumn("engineering_json", ormschema.Binary()),
		requiredColumn("status", ormschema.TextKey(191)),
		requiredColumn("revision", ormschema.BigInt()),
		requiredColumn("current_definition_revision", ormschema.BigInt()),
		requiredColumn("current_release_revision", ormschema.BigInt()),
		ormschema.Column("current_deployment_json", ormschema.Binary()),
		ormschema.Column("active_code", ormschema.TextKey(191)),
		requiredColumn("created_at", ormschema.BigInt()),
		requiredColumn("updated_at", ormschema.BigInt()),
	).PrimaryKey("id").Unique("product_id").Unique("workspace_id", "product_id").Unique("workspace_id", "active_code")
}

func productRevisionsTable(renderer ormschema.Renderer) *ormschema.TableBuilder {
	return ormschema.NewTableWithRequiredColumns(renderer, TableProductRevisions, physicalID()).IfNotExists().Columns(
		requiredColumn("workspace_id", ormschema.TextKey(191)),
		requiredColumn("product_id", ormschema.TextKey(191)),
		requiredColumn("revision_number", ormschema.BigInt()),
		requiredColumn("revision_json", ormschema.Binary()),
		requiredColumn("created_at", ormschema.BigInt()),
	).PrimaryKey("id").Unique("workspace_id", "product_id", "revision_number")
}

func featuresTable(renderer ormschema.Renderer) *ormschema.TableBuilder {
	return ormschema.NewTableWithRequiredColumns(renderer, TableFeatures, physicalID()).IfNotExists().Columns(
		requiredColumn("workspace_id", ormschema.TextKey(191)),
		requiredColumn("product_id", ormschema.TextKey(191)),
		requiredColumn("feature_id", ormschema.TextKey(191)),
		requiredColumn("code", ormschema.TextKey(191)),
		requiredColumn("status", ormschema.TextKey(191)),
		requiredColumn("current_revision", ormschema.BigInt()),
		requiredColumn("confirmed_revision", ormschema.BigInt()),
		requiredColumn("delivery_sequence", ormschema.BigInt()),
		ormschema.Column("queued_at", ormschema.BigInt()),
		requiredColumn("delivery_run_id", ormschema.TextKey(191)),
		requiredColumn("installed_release_id", ormschema.TextKey(191)),
		ormschema.Column("draft_json", ormschema.Binary()),
		requiredColumn("created_at", ormschema.BigInt()),
		requiredColumn("updated_at", ormschema.BigInt()),
	).PrimaryKey("id").Unique("feature_id").Unique("workspace_id", "product_id", "feature_id").Unique("workspace_id", "product_id", "code")
}

func featureRevisionsTable(renderer ormschema.Renderer) *ormschema.TableBuilder {
	return ormschema.NewTableWithRequiredColumns(renderer, TableFeatureRevisions, physicalID()).IfNotExists().Columns(
		requiredColumn("workspace_id", ormschema.TextKey(191)),
		requiredColumn("product_id", ormschema.TextKey(191)),
		requiredColumn("feature_id", ormschema.TextKey(191)),
		requiredColumn("revision_number", ormschema.BigInt()),
		requiredColumn("revision_json", ormschema.Binary()),
		requiredColumn("created_at", ormschema.BigInt()),
	).PrimaryKey("id").Unique("workspace_id", "product_id", "feature_id", "revision_number")
}

func runsTable(renderer ormschema.Renderer) *ormschema.TableBuilder {
	return ormschema.NewTableWithRequiredColumns(renderer, TableRuns, physicalID()).IfNotExists().Columns(
		requiredColumn("workspace_id", ormschema.TextKey(191)),
		requiredColumn("run_id", ormschema.TextKey(191)),
		requiredColumn("product_id", ormschema.TextKey(191)),
		requiredColumn("mode", ormschema.TextKey(191)),
		requiredColumn("source_revision", ormschema.TextKey(191)),
		requiredColumn("source_ref", ormschema.LongText()),
		requiredColumn("name", ormschema.LongText()),
		requiredColumn("code", ormschema.TextKey(191)),
		requiredColumn("goal", ormschema.LongText()),
		requiredColumn("target_date", ormschema.TextKey(191)),
		requiredColumn("stage", ormschema.TextKey(191)),
		requiredColumn("revision", ormschema.BigInt()),
		requiredColumn("product_snapshot_json", ormschema.Binary()),
		requiredColumn("feature_snapshot_json", ormschema.Binary()),
		requiredColumn("members_json", ormschema.Binary()),
		requiredColumn("active_delivery_unit_id", ormschema.TextKey(191)),
		ormschema.Column("executable_revision_json", ormschema.Binary()),
		ormschema.Column("acceptance_review_json", ormschema.Binary()),
		requiredColumn("created_at", ormschema.BigInt()),
		requiredColumn("updated_at", ormschema.BigInt()),
	).PrimaryKey("id").Unique("run_id").Unique("workspace_id", "run_id")
}

func componentTable(renderer ormschema.Renderer, table, idColumn string) *ormschema.TableBuilder {
	return ormschema.NewTableWithRequiredColumns(renderer, table, physicalID()).IfNotExists().Columns(
		requiredColumn("workspace_id", ormschema.TextKey(191)),
		requiredColumn("run_id", ormschema.TextKey(191)),
		requiredColumn(idColumn, ormschema.TextKey(191)),
		requiredColumn("ordinal", ormschema.BigInt()),
		requiredColumn("value_json", ormschema.Binary()),
	).PrimaryKey("id").Unique("workspace_id", "run_id", idColumn)
}

func releasesTable(renderer ormschema.Renderer) *ormschema.TableBuilder {
	return ormschema.NewTableWithRequiredColumns(renderer, TableReleases, physicalID()).IfNotExists().Columns(
		requiredColumn("workspace_id", ormschema.TextKey(191)),
		requiredColumn("run_id", ormschema.TextKey(191)),
		requiredColumn("release_id", ormschema.TextKey(191)),
		requiredColumn("ordinal", ormschema.BigInt()),
		requiredColumn("status", ormschema.TextKey(64)),
		requiredColumn("artifacts_complete", ormschema.Boolean()),
		requiredColumn("created_at", ormschema.BigInt()),
		requiredColumn("status_at", ormschema.BigInt()),
		requiredColumn("value_json", ormschema.Binary()),
	).PrimaryKey("id").Unique("workspace_id", "run_id", "release_id")
}

func releaseAttemptsTable(renderer ormschema.Renderer) *ormschema.TableBuilder {
	return ormschema.NewTableWithRequiredColumns(renderer, TableReleaseAttempts, physicalID()).IfNotExists().Columns(
		requiredColumn("workspace_id", ormschema.TextKey(191)),
		requiredColumn("run_id", ormschema.TextKey(191)),
		requiredColumn("release_id", ormschema.TextKey(191)),
		requiredColumn("attempt_id", ormschema.TextKey(191)),
		requiredColumn("outcome", ormschema.TextKey(64)),
		requiredColumn("started_at", ormschema.BigInt()),
		ormschema.Column("resolved_at", ormschema.BigInt()),
	).PrimaryKey("id").Unique("workspace_id", "run_id", "release_id", "attempt_id")
}

func requiredColumn(name string, kind ormschema.ColumnType) ormschema.ColumnDefinition {
	return ormschema.Column(name, kind).NotNull()
}

func physicalID() ormschema.ColumnDefinition {
	return ormschema.Column("id", ormschema.BigInt()).NotNull().AutoIncrement()
}

func Migrations(driver string) ([]ormmigration.Migration, error) {
	renderer, err := ormdialect.ParseRenderer(driver, "", "")
	if err != nil {
		return nil, err
	}
	return migrationsForRenderer(driver, renderer)
}

func migrationsForRenderer(driver string, renderer baseSQLRenderer) ([]ormmigration.Migration, error) {
	statements, err := schemaStatements(driver, renderer)
	if err != nil {
		return nil, err
	}
	archiveStatements, err := archiveSchemaStatements(driver, renderer)
	if err != nil {
		return nil, err
	}
	statements = append(statements, archiveStatements...)
	tables := make([]ormmigration.Table, 0, len(baselineTables()))
	for _, table := range baselineTables() {
		tables = append(tables, ormmigration.Table{Name: table})
	}
	return []ormmigration.Migration{{
		Version: 1, Name: "delivery_relational_baseline", Statements: statements,
		Baseline: &ormmigration.Baseline{Tables: tables},
	}}, nil
}
