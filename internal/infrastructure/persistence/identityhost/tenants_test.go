package identityhost

import (
	"strings"
	"testing"

	"github.com/domainry/domainry-foundation/schemaownership"
	"github.com/domainry/domainry-orm/dialect"
)

func TestTenantTableDoesNotRepeatDatabaseName(t *testing.T) {
	if tenantTable != "tenants" {
		t.Fatalf("tenant table = %q, want tenants", tenantTable)
	}
	if strings.HasPrefix(tenantTable, "delivery_") {
		t.Fatalf("tenant table %q repeats the standalone database name", tenantTable)
	}
}

func TestTenantOwnershipMatchesPhysicalSchema(t *testing.T) {
	if err := schemaownership.ValidateAll(SchemaOwnership()); err != nil {
		t.Fatal(err)
	}
	renderer, err := dialect.ParseRenderer("mysql", "", "")
	if err != nil {
		t.Fatal(err)
	}
	statement, arguments, err := tenantTableDDL(renderer)
	if err != nil || len(arguments) != 0 {
		t.Fatalf("tenant DDL args=%v err=%v", arguments, err)
	}
	upper := strings.ToUpper(statement)
	if !strings.Contains(upper, "`ID` BIGINT NOT NULL AUTO_INCREMENT") || !strings.Contains(upper, "PRIMARY KEY (`ID`)") || !strings.Contains(upper, "UNIQUE (`TENANT_ID`)") {
		t.Fatalf("tenant physical schema does not match ownership: %s", statement)
	}
}
