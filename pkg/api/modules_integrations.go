package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"
)

// IntegrationsModuleDeps is the narrow set of dependencies the
// user-facing integrations module needs to mount its routes.
type IntegrationsModuleDeps struct {
	ExternalDestinationStore      ExternalDestinationStore
	WorkspaceStore                WorkspaceStore
	UserStore                     UserStore
	AuditLogStore                 AuditLogStore
	AuthMiddleware                func(http.Handler) http.Handler
	CSRFMiddleware                func(http.Handler) http.Handler
	ProtectedWithAPIKeyPermission func(string, http.HandlerFunc) http.HandlerFunc
}

// IntegrationsModule mounts user-facing integration routes
// (currently the Velox destination endpoints under
// /api/v1/integrations/velox/destinations). It is separate from
// VeloxBFFModule because these routes are part of the workspace
// integration surface, not the Velox BFF proxy.
type IntegrationsModule struct {
	deps IntegrationsModuleDeps
}

// NewIntegrationsModule creates the integrations module.
func NewIntegrationsModule(deps IntegrationsModuleDeps) RouteModule {
	return &IntegrationsModule{deps: deps}
}

// Compile-time assertion: IntegrationsModule implements RouteModule.
var _ RouteModule = (*IntegrationsModule)(nil)

func (m *IntegrationsModule) Register(mux chi.Router) {
	if mux == nil {
		return
	}
	if m.deps.ExternalDestinationStore == nil || m.deps.WorkspaceStore == nil {
		return
	}

	wrap := func(permission string, h http.HandlerFunc) http.Handler {
		if m.deps.ProtectedWithAPIKeyPermission != nil {
			return m.deps.ProtectedWithAPIKeyPermission(permission, h)
		}
		var handler http.Handler = h
		if m.deps.CSRFMiddleware != nil {
			handler = m.deps.CSRFMiddleware(handler)
		}
		if m.deps.AuthMiddleware != nil {
			handler = m.deps.AuthMiddleware(handler)
		}
		return handler
	}

	if m.deps.UserStore != nil && m.deps.AuditLogStore != nil {
		mux.Method(http.MethodPost, "/api/v1/integrations/velox/destinations",
			wrap("accounts", m.handleCreateIntegrationVeloxDestination))
	} else {
		mux.Method(http.MethodPost, "/api/v1/integrations/velox/destinations",
			wrap("accounts", func(w http.ResponseWriter, req *http.Request) {
				writeError(w, http.StatusNotImplemented, "destination creation not configured")
			}))
	}

	mux.Method(http.MethodGet, "/api/v1/integrations/velox/destinations",
		wrap("read", m.handleListIntegrationVeloxDestinations))
	mux.Method(http.MethodGet, "/api/v1/integrations/velox/destinations/{id}",
		wrap("read", m.handleGetIntegrationVeloxDestination))
	mux.Method(http.MethodDelete, "/api/v1/integrations/velox/destinations/{id}",
		wrap("accounts", m.handleDeleteIntegrationVeloxDestination))
	mux.Method(http.MethodPatch, "/api/v1/integrations/velox/destinations/{id}",
		wrap("accounts", m.handleUpdateIntegrationVeloxDestination))
}
