package httpapi

import (
	"fmt"
	"net/http"
	"strings"

	actioncontract "github.com/domainry/domainry-foundation/action"
	"github.com/domainry/domainry-foundation/modulehttp"
	identitysdk "github.com/domainry/domainry-identity-sdk"

	"github.com/domainry/domainry-delivery/internal/application"
	"github.com/domainry/domainry-delivery/internal/domain"
)

type moduleAdapter struct {
	handler http.Handler
	routes  []modulehttp.Route
}

func (*moduleAdapter) ContractVersion() string { return modulehttp.ContractVersion }
func (*moduleAdapter) Owner() string           { return "delivery" }
func (*moduleAdapter) Name() string            { return "management" }
func (adapter *moduleAdapter) Handler() http.Handler {
	return adapter.handler
}
func (adapter *moduleAdapter) Routes() []modulehttp.Route {
	return append([]modulehttp.Route(nil), adapter.routes...)
}

func NewModuleAdapter(service *application.Service, runtimeID string) (modulehttp.Adapter, error) {
	if service == nil {
		return nil, fmt.Errorf("Delivery module HTTP service is required")
	}
	handler := &Handler{service: service, runtimeID: strings.TrimSpace(runtimeID)}
	mux := http.NewServeMux()
	routes := moduleRoutes()
	handlers := map[string]http.HandlerFunc{
		"delivery.http.session.get":                     handler.session,
		"delivery.http.products.list":                   handler.listProducts,
		"delivery.http.products.archived_list":          handler.listArchivedProducts,
		"delivery.http.products.get":                    handler.getProduct,
		"delivery.http.products.agent_context":          handler.getProductAgentContext,
		"delivery.http.products.command":                handler.dispatchProduct,
		"delivery.http.feature_messages.append":         handler.appendFeatureMessage,
		"delivery.http.feature_messages.list":           handler.listFeatureMessages,
		"delivery.http.feature_attachments.upload":      handler.uploadFeatureAttachment,
		"delivery.http.feature_attachments.list":        handler.listFeatureAttachments,
		"delivery.http.feature_attachments.download":    handler.downloadFeatureAttachment,
		"delivery.http.feature_attachments.remove":      handler.removeFeatureAttachment,
		"delivery.http.delivery_runs.start":             handler.startDelivery,
		"delivery.http.delivery_runs.list":              handler.listDeliveryRuns,
		"delivery.http.delivery_runs.summaries":         handler.listDeliveryRunSummaries,
		"delivery.http.delivery_runs.get":               handler.getDeliveryRun,
		"delivery.http.delivery_runs.agent_context":     handler.getAgentContext,
		"delivery.http.acceptance_attachments.upload":   handler.uploadAcceptanceAttachment,
		"delivery.http.acceptance_attachments.download": handler.downloadAcceptanceAttachment,
		"delivery.http.acceptance_attachments.remove":   handler.removeAcceptanceAttachment,
		"delivery.http.delivery_runs.command":           handler.dispatch,
	}
	for _, route := range routes {
		implementation, found := handlers[route.Action.Key]
		if !found {
			return nil, fmt.Errorf("Delivery Action %q has no HTTP handler", route.Action.Key)
		}
		mux.HandleFunc(route.Pattern(), handler.withPrincipalTenant(implementation))
		delete(handlers, route.Action.Key)
	}
	if len(handlers) != 0 {
		return nil, fmt.Errorf("Delivery module HTTP handlers have no Action routes")
	}
	adapter := &moduleAdapter{handler: handler.securityHeaders(mux), routes: routes}
	if err := modulehttp.ValidateAdapter(adapter); err != nil {
		return nil, err
	}
	return adapter, nil
}

func (handler *Handler) withPrincipalTenant(next http.HandlerFunc) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		principal, ok := identitysdk.PrincipalFromContext(request.Context())
		tenantID := strings.TrimSpace(principal.TenantID)
		if !ok || !principal.Known || tenantID == "" {
			handler.writeError(writer, request, domain.Forbidden("authentication_required"))
			return
		}
		request.SetPathValue("tenantID", tenantID)
		next(writer, request)
	}
}

func ModuleAuthorizationActions() []actioncontract.ActionDefinition {
	actions := permissionActions()
	for _, route := range moduleRoutes() {
		actions = append(actions, actioncontract.CloneDefinition(route.Action))
	}
	return actions
}

func moduleRoutes() []modulehttp.Route {
	type routeSpec struct {
		key, method, path, operation, label, audit string
		effect                                     actioncontract.EffectClass
		risk                                       actioncontract.RiskLevel
	}
	read := func(key, path, operation, label, audit string) routeSpec {
		return routeSpec{key: key, method: http.MethodGet, path: path, operation: operation, label: label, audit: audit, effect: actioncontract.EffectRead, risk: actioncontract.RiskLow}
	}
	write := func(key, method, path, operation, label, audit string) routeSpec {
		return routeSpec{key: key, method: method, path: path, operation: operation, label: label, audit: audit, effect: actioncontract.EffectWrite, risk: actioncontract.RiskMedium}
	}
	specs := []routeSpec{
		read("delivery.http.session.get", "/delivery/session", "session_get", "Read Delivery session", "delivery_session_read"),
		read("delivery.http.products.list", "/delivery/products", "products_list", "List products", "delivery_product_read"),
		read("delivery.http.products.archived_list", "/delivery/products/archived", "archived_products_list", "List archived products", "delivery_product_read"),
		read("delivery.http.products.get", "/delivery/products/{productID}", "product_get", "Read product", "delivery_product_read"),
		read("delivery.http.products.agent_context", "/delivery/products/{productID}/agent-context", "product_agent_context", "Read product agent context", "delivery_product_context_read"),
		write("delivery.http.products.command", http.MethodPost, "/delivery/products/{productID}/commands", "product_command", "Run product command", "delivery_product_command"),
		write("delivery.http.feature_messages.append", http.MethodPost, "/delivery/products/{productID}/features/{featureID}/messages", "feature_message_append", "Append feature message", "delivery_feature_message_write"),
		read("delivery.http.feature_messages.list", "/delivery/products/{productID}/features/{featureID}/messages", "feature_messages_list", "List feature messages", "delivery_feature_message_read"),
		write("delivery.http.feature_attachments.upload", http.MethodPost, "/delivery/products/{productID}/features/{featureID}/attachments", "feature_attachment_upload", "Upload feature attachment", "delivery_feature_attachment_write"),
		read("delivery.http.feature_attachments.list", "/delivery/products/{productID}/features/{featureID}/attachments", "feature_attachments_list", "List feature attachments", "delivery_feature_attachment_read"),
		read("delivery.http.feature_attachments.download", "/delivery/products/{productID}/features/{featureID}/attachments/{attachmentID}", "feature_attachment_download", "Download feature attachment", "delivery_feature_attachment_read"),
		write("delivery.http.feature_attachments.remove", http.MethodDelete, "/delivery/products/{productID}/features/{featureID}/attachments/{attachmentID}", "feature_attachment_remove", "Remove feature attachment", "delivery_feature_attachment_write"),
		write("delivery.http.delivery_runs.start", http.MethodPost, "/delivery/products/{productID}/delivery-runs/{deliveryRunID}", "delivery_run_start", "Start delivery run", "delivery_run_write"),
		read("delivery.http.delivery_runs.list", "/delivery/delivery-runs", "delivery_runs_list", "List delivery runs", "delivery_run_read"),
		read("delivery.http.delivery_runs.summaries", "/delivery/delivery-run-summaries", "delivery_run_summaries", "List delivery run summaries", "delivery_run_read"),
		read("delivery.http.delivery_runs.get", "/delivery/delivery-runs/{deliveryRunID}", "delivery_run_get", "Read delivery run", "delivery_run_read"),
		read("delivery.http.delivery_runs.agent_context", "/delivery/delivery-runs/{deliveryRunID}/agent-context", "delivery_run_agent_context", "Read delivery run agent context", "delivery_run_context_read"),
		write("delivery.http.acceptance_attachments.upload", http.MethodPost, "/delivery/delivery-runs/{deliveryRunID}/acceptance-attachments", "acceptance_attachment_upload", "Upload acceptance attachment", "delivery_acceptance_attachment_write"),
		read("delivery.http.acceptance_attachments.download", "/delivery/delivery-runs/{deliveryRunID}/acceptance-attachments/{attachmentID}", "acceptance_attachment_download", "Download acceptance attachment", "delivery_acceptance_attachment_read"),
		write("delivery.http.acceptance_attachments.remove", http.MethodDelete, "/delivery/delivery-runs/{deliveryRunID}/acceptance-attachments/{attachmentID}", "acceptance_attachment_remove", "Remove acceptance attachment", "delivery_acceptance_attachment_write"),
		write("delivery.http.delivery_runs.command", http.MethodPost, "/delivery/delivery-runs/{deliveryRunID}/commands", "delivery_run_command", "Run delivery command", "delivery_run_command"),
	}
	routes := make([]modulehttp.Route, 0, len(specs))
	for _, spec := range specs {
		action := actioncontract.ActionDefinition{
			Key: spec.key, Owner: "module:delivery", SourceKind: "module_http",
			CapabilityKey: "delivery.management", CapabilityLabel: "Delivery management",
			OperationKey: spec.operation, OperationLabel: spec.label, Label: spec.label,
			Exposures:     []actioncontract.Exposure{actioncontract.ExposurePublic, actioncontract.ExposureManagement, actioncontract.ExposureOps},
			Authorization: actioncontract.Authorization{Strategy: actioncontract.AuthorizationAuthenticated},
			HTTP:          &actioncontract.HTTPBinding{Method: spec.method, RouteTemplate: spec.path},
			EffectClass:   spec.effect, RiskLevel: spec.risk, IdempotencyDecision: "source_command", AuditClass: spec.audit,
			LifecycleStatus: actioncontract.LifecycleActive,
		}
		if spec.effect == actioncontract.EffectRead {
			action.IdempotencyDecision = "not_applicable"
		}
		routes = append(routes, modulehttp.Route{Action: action})
	}
	return routes
}

func permissionActions() []actioncontract.ActionDefinition {
	type permissionSpec struct {
		key, resource, operation, resourceLabel, operationLabel, label string
		effect                                                         actioncontract.EffectClass
		risk                                                           actioncontract.RiskLevel
	}
	specs := []permissionSpec{
		{application.PermissionProductRead, "delivery_product", "read", "Products", "Read", "Read products", actioncontract.EffectRead, actioncontract.RiskLow},
		{application.PermissionProductWrite, "delivery_product", "write", "Products", "Write", "Write products", actioncontract.EffectWrite, actioncontract.RiskMedium},
		{application.PermissionDeliveryRunRead, "delivery_run", "read", "Delivery runs", "Read", "Read delivery runs", actioncontract.EffectRead, actioncontract.RiskLow},
		{application.PermissionDeliveryRunWrite, "delivery_run", "write", "Delivery runs", "Write", "Write delivery runs", actioncontract.EffectWrite, actioncontract.RiskHigh},
		{application.PermissionDeploymentRecord, "delivery_deployment", "record", "Deployments", "Record", "Record deployment results", actioncontract.EffectWrite, actioncontract.RiskCritical},
	}
	actions := make([]actioncontract.ActionDefinition, 0, len(specs))
	for _, spec := range specs {
		i18n := actioncontract.PermissionLocalizedText{
			"en": {ModuleLabel: "Delivery", GroupLabel: "Product delivery", ResourceLabel: spec.resourceLabel, OperationLabel: spec.operationLabel, Label: spec.label},
		}
		actions = append(actions, actioncontract.ActionDefinition{
			Key: spec.key, Owner: "module:delivery", SourceKind: "application_action",
			CapabilityKey: "delivery.management", CapabilityLabel: "Delivery management",
			OperationKey: spec.operation, OperationLabel: spec.operationLabel, Label: spec.label,
			Exposures:     []actioncontract.Exposure{actioncontract.ExposurePublic, actioncontract.ExposureManagement, actioncontract.ExposureOps},
			Authorization: actioncontract.Authorization{Strategy: actioncontract.AuthorizationAuthenticated},
			NonHTTP:       []actioncontract.NonHTTPBinding{{Kind: "application_service", InvocationKey: spec.key}},
			Permission: &actioncontract.PermissionDefinition{
				Key: spec.key, Owner: "module:delivery", ModuleKey: "delivery", GroupKey: "delivery",
				ResourceKey: spec.resource, OperationKey: spec.operation, Label: spec.label, Category: "Product delivery",
				GrantMode: actioncontract.PermissionGrantInternal, ScopeKind: actioncontract.PermissionScopeNone,
				DefaultLocale: "en", I18n: i18n, LifecycleStatus: actioncontract.LifecycleActive,
			},
			EffectClass: spec.effect, RiskLevel: spec.risk, IdempotencyDecision: "not_applicable", AuditClass: "delivery_permission",
			LifecycleStatus: actioncontract.LifecycleActive,
		})
	}
	return actions
}

var _ modulehttp.Adapter = (*moduleAdapter)(nil)
