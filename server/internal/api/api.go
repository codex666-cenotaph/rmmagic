// Package api implements the REST API for the dashboard and public API
// clients. Every route is declared in the central registry with its
// required permission; a test asserts the invariant, so an endpoint
// without an authorization declaration cannot exist.
package api

import (
	"context"
	"errors"
	"log/slog"

	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/clientip"
	"github.com/codex666-cenotaph/rmmagic/server/internal/gateway"
	"github.com/codex666-cenotaph/rmmagic/server/internal/secrets"
	"github.com/codex666-cenotaph/rmmagic/server/internal/storage"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
	"github.com/codex666-cenotaph/rmmagic/server/internal/winget"
	"github.com/codex666-cenotaph/rmmagic/shared/hybridsig"
)

// PermSelf marks routes any fully authenticated principal may call
// (own-account operations); no RBAC permission is required.
const PermSelf auth.Permission = "self"

type Server struct {
	Store        *store.Store
	Box          *secrets.Box
	Log          *slog.Logger
	CookieSecure bool
	// AllowedOrigins are extra origins (normalized scheme://host[:port],
	// see ParseAllowedOrigins) whose cookie-authenticated state-changing
	// requests are accepted, in addition to the request's own origin
	// (RMM_PUBLIC_URL; see csrf.go).
	AllowedOrigins []string
	SessionTTL     time.Duration
	TOTPIssuer     string
	// BlastRadius is the device count above which dispatches and
	// schedules require a confirmation token (mass-action safeguard).
	BlastRadius int
	// Gateway, when set, is notified to kick live agent connections on
	// decommission.
	Gateway *gateway.Gateway
	// Assistant, when set, enables the in-dashboard AI assistant
	// (/api/v1/assistant/chat). Nil leaves the endpoint returning 503.
	Assistant *Assistant
	// Blobs stores/serves large artifacts (agent release binaries). When
	// nil, server-hosted release upload/download is unavailable.
	Blobs storage.Store
	// DiscoveryInterval is how often agents re-run software discovery
	// (returned in the discovery response). Zero = the default (6h).
	DiscoveryInterval time.Duration
	// Winget is the searchable winget catalog behind the app package
	// wizard's package search (downloaded on first use).
	Winget *winget.Catalog

	// ClientIP resolves the real client address, honouring forwarding
	// headers only from trusted proxies (RMM_TRUSTED_PROXIES). Nil
	// trusts no proxy: the direct peer address is used.
	ClientIP *clientip.Resolver

	loginLimiter *rateLimiter
	// enrollLimiter bounds enrollment requests per client address; it
	// is generous so a site enrolling many machines from behind one NAT
	// address still works. enrollFailLimiter is the tight budget of
	// failed (bad-token) attempts per address that stops token guessing.
	enrollLimiter     *rateLimiter
	enrollFailLimiter *rateLimiter
	// packSyncLimiter / packResultsLimiter bound the monitoring-pack
	// agent endpoints per device.
	packSyncLimiter    *rateLimiter
	packResultsLimiter *rateLimiter

	// bundled is the outcome of registering the agent binaries compiled
	// into this server image (see bundled_agents.go), shown on Agent
	// Updates so a refused registration doesn't go unnoticed.
	bundledMu   sync.Mutex
	bundled     *BundledStatus
	bundledKeys *bundledKeyInfo

	// ObjectStorage says where release binaries are stored and whether
	// that link is encrypted (post-quantum status page). Set by main.
	ObjectStorage ObjectStorageInfo

	cmdKeyOnce sync.Once
	cmdKey     *hybridsig.PrivateKey

	internalOnce    sync.Once
	internalHandler http.Handler
	// testProvider, when set (tests only), replaces the configured AI
	// provider so chat flows can be exercised without a real model.
	testProvider provider
}

func NewServer(st *store.Store, box *secrets.Box, log *slog.Logger, cookieSecure bool) *Server {
	return &Server{
		Store:              st,
		Box:                box,
		Log:                log,
		CookieSecure:       cookieSecure,
		SessionTTL:         12 * time.Hour,
		TOTPIssuer:         "rmmagic",
		BlastRadius:        defaultBlastRadius,
		loginLimiter:       newRateLimiter(10, time.Minute),
		enrollLimiter:      newRateLimiter(enrollPerMinute, time.Minute),
		enrollFailLimiter:  newRateLimiter(10, time.Minute),
		packSyncLimiter:    newRateLimiter(packSyncPerMinute, time.Minute),
		packResultsLimiter: newRateLimiter(packResultsPerMinute, time.Minute),
		Winget:             winget.NewCatalog(os.Getenv("RMM_WINGET_SOURCE_URL")),
	}
}

// Route is one API endpoint. Exactly one of Public or a non-empty Perm
// must be set; AllowPendingMFA additionally admits sessions that have
// not yet completed the MFA step (only the MFA/logout endpoints).
type Route struct {
	Method          string
	Pattern         string
	Public          bool
	Perm            auth.Permission
	AllowPendingMFA bool
	// HumanOnly routes are never exposed to the in-process assistant
	// bridge (the handler also refuses API tokens).
	HumanOnly bool
	Handler   http.HandlerFunc
}

func (s *Server) Routes() []Route {
	return []Route{
		{Method: "POST", Pattern: "/api/v1/auth/login", Public: true, Handler: s.handleLogin},
		{Method: "POST", Pattern: "/api/v1/auth/mfa/verify", Perm: PermSelf, AllowPendingMFA: true, Handler: s.handleMFAVerify},
		{Method: "POST", Pattern: "/api/v1/auth/logout", Perm: PermSelf, AllowPendingMFA: true, Handler: s.handleLogout},
		{Method: "GET", Pattern: "/api/v1/auth/me", Perm: PermSelf, Handler: s.handleMe},
		{Method: "GET", Pattern: "/api/v1/version", Perm: PermSelf, Handler: s.handleVersion},
		{Method: "GET", Pattern: "/api/v1/version/changes", Perm: PermSelf, Handler: s.handleVersionChanges},
		{Method: "POST", Pattern: "/api/v1/auth/mfa/setup", Perm: PermSelf, Handler: s.handleMFASetup},
		{Method: "POST", Pattern: "/api/v1/auth/mfa/enable", Perm: PermSelf, Handler: s.handleMFAEnable},

		{Method: "GET", Pattern: "/api/v1/customers", Perm: auth.PermOrgRead, Handler: s.handleListCustomers},
		{Method: "POST", Pattern: "/api/v1/customers", Perm: auth.PermOrgManage, Handler: s.handleCreateCustomer},
		{Method: "PATCH", Pattern: "/api/v1/customers/{id}", Perm: auth.PermOrgManage, Handler: s.handleRenameCustomer},
		{Method: "DELETE", Pattern: "/api/v1/customers/{id}", Perm: auth.PermOrgManage, Handler: s.handleDeleteCustomer},
		{Method: "GET", Pattern: "/api/v1/customers/{id}/sites", Perm: auth.PermOrgRead, Handler: s.handleListSites},
		{Method: "POST", Pattern: "/api/v1/customers/{id}/sites", Perm: auth.PermOrgManage, Handler: s.handleCreateSite},
		{Method: "PATCH", Pattern: "/api/v1/sites/{id}", Perm: auth.PermOrgManage, Handler: s.handleUpdateSite},
		{Method: "DELETE", Pattern: "/api/v1/sites/{id}", Perm: auth.PermOrgManage, Handler: s.handleDeleteSite},

		{Method: "GET", Pattern: "/api/v1/users", Perm: auth.PermUsersRead, Handler: s.handleListUsers},
		{Method: "POST", Pattern: "/api/v1/users", Perm: auth.PermUsersManage, Handler: s.handleCreateUser},
		{Method: "PATCH", Pattern: "/api/v1/users/{id}", Perm: auth.PermUsersManage, Handler: s.handleUpdateUser},
		{Method: "GET", Pattern: "/api/v1/roles", Perm: auth.PermUsersRead, Handler: s.handleListRoles},
		{Method: "POST", Pattern: "/api/v1/users/{id}/assignments", Perm: auth.PermUsersManage, Handler: s.handleCreateAssignment},
		{Method: "DELETE", Pattern: "/api/v1/assignments/{id}", Perm: auth.PermUsersManage, Handler: s.handleDeleteAssignment},

		{Method: "GET", Pattern: "/api/v1/api-tokens", Perm: auth.PermTokensManage, Handler: s.handleListAPITokens},
		{Method: "POST", Pattern: "/api/v1/api-tokens", Perm: auth.PermTokensManage, Handler: s.handleCreateAPIToken},
		{Method: "DELETE", Pattern: "/api/v1/api-tokens/{id}", Perm: auth.PermTokensManage, Handler: s.handleRevokeAPIToken},

		{Method: "GET", Pattern: "/api/v1/audit", Perm: auth.PermAuditRead, Handler: s.handleListAudit},
		// Service reports (Reports page): a customer's or the visible fleet's history.
		{Method: "GET", Pattern: "/api/v1/reports/service", Perm: auth.PermDevicesRead, Handler: s.handleServiceReport},

		// In-dashboard AI assistant. Any authenticated user may chat; each
		// tool it runs is authorized against the user's own grants.
		// Configuring it (provider/model/API key) is a tenant-admin action.
		{Method: "POST", Pattern: "/api/v1/assistant/chat", Perm: PermSelf, Handler: s.handleAssistantChat},
		{Method: "GET", Pattern: "/api/v1/assistant/conversations", Perm: PermSelf, Handler: s.handleListAssistantConversations},
		{Method: "GET", Pattern: "/api/v1/assistant/conversations/{id}", Perm: PermSelf, Handler: s.handleGetAssistantConversation},
		{Method: "DELETE", Pattern: "/api/v1/assistant/conversations/{id}", Perm: PermSelf, Handler: s.handleDeleteAssistantConversation},
		// One-time run proposals: the assistant proposes (scripts.execute,
		// checked on the device), only the signed-in person decides.
		{Method: "POST", Pattern: "/api/v1/assistant/proposals", Perm: auth.PermScriptsExecute, Handler: s.handleCreateRunProposal},
		{Method: "GET", Pattern: "/api/v1/assistant/proposals/{id}", Perm: PermSelf, Handler: s.handleGetRunProposal},
		{Method: "POST", Pattern: "/api/v1/assistant/proposals/{id}/approve", Perm: PermSelf, Handler: s.handleApproveRunProposal, HumanOnly: true},
		{Method: "POST", Pattern: "/api/v1/assistant/proposals/{id}/reject", Perm: PermSelf, Handler: s.handleRejectRunProposal, HumanOnly: true},
		{Method: "GET", Pattern: "/api/v1/assistant/settings", Perm: auth.PermTenantManage, Handler: s.handleGetAssistantSettings},
		{Method: "PUT", Pattern: "/api/v1/assistant/settings", Perm: auth.PermTenantManage, Handler: s.handleUpdateAssistantSettings},

		// Remote access (ScreenConnect) link template for device buttons.
		{Method: "GET", Pattern: "/api/v1/settings/remote-access", Perm: auth.PermDevicesRead, Handler: s.handleGetRemoteAccess},
		{Method: "PUT", Pattern: "/api/v1/settings/remote-access", Perm: auth.PermTenantManage, Handler: s.handleUpdateRemoteAccess},
		{Method: "GET", Pattern: "/api/v1/settings/script-versions", Perm: auth.PermTenantManage, Handler: s.handleGetScriptVersionSettings},
		{Method: "PUT", Pattern: "/api/v1/settings/script-versions", Perm: auth.PermTenantManage, Handler: s.handleUpdateScriptVersionSettings},
		{Method: "GET", Pattern: "/api/v1/settings/log-retention", Perm: auth.PermTenantManage, Handler: s.handleGetLogRetention},
		{Method: "PUT", Pattern: "/api/v1/settings/log-retention", Perm: auth.PermTenantManage, Handler: s.handleUpdateLogRetention},
		{Method: "GET", Pattern: "/api/v1/settings/maintenance", Perm: auth.PermTenantManage, Handler: s.handleGetMaintenance},
		{Method: "PUT", Pattern: "/api/v1/settings/maintenance", Perm: auth.PermTenantManage, Handler: s.handleUpdateMaintenance},

		{Method: "GET", Pattern: "/api/v1/enrollment-tokens", Perm: auth.PermDevicesEnroll, Handler: s.handleListEnrollmentTokens},
		{Method: "POST", Pattern: "/api/v1/enrollment-tokens", Perm: auth.PermDevicesEnroll, Handler: s.handleCreateEnrollmentToken},
		{Method: "DELETE", Pattern: "/api/v1/enrollment-tokens/{id}", Perm: auth.PermDevicesEnroll, Handler: s.handleRevokeEnrollmentToken},

		// Fleet-wide aggregates for the dashboard (latest metrics per
		// device, trend series, 24h job rollups), scope-filtered like
		// the device list.
		{Method: "GET", Pattern: "/api/v1/dashboard/fleet", Perm: auth.PermDevicesRead, Handler: s.handleFleetDashboard},
		{Method: "GET", Pattern: "/api/v1/devices", Perm: auth.PermDevicesRead, Handler: s.handleListDevices},
		// Paged + filtered device list for screens people read.
		{Method: "GET", Pattern: "/api/v1/devices/search", Perm: auth.PermDevicesRead, Handler: s.handleSearchDevices},
		{Method: "GET", Pattern: "/api/v1/devices/{id}", Perm: auth.PermDevicesRead, Handler: s.handleGetDevice},
		{Method: "GET", Pattern: "/api/v1/devices/{id}/stats", Perm: auth.PermDevicesRead, Handler: s.handleDeviceStats},
		{Method: "GET", Pattern: "/api/v1/devices/{id}/health", Perm: auth.PermDevicesRead, Handler: s.handleDeviceHealth},
		{Method: "GET", Pattern: "/api/v1/devices/{id}/hardware", Perm: auth.PermDevicesRead, Handler: s.handleDeviceHardware},
		{Method: "GET", Pattern: "/api/v1/devices/{id}/tags", Perm: auth.PermDevicesRead, Handler: s.handleGetDeviceTags},
		{Method: "PUT", Pattern: "/api/v1/devices/{id}/tags", Perm: auth.PermDevicesManage, Handler: s.handleSetDeviceTags},
		{Method: "POST", Pattern: "/api/v1/devices/{id}/tags/{tag}/suppress", Perm: auth.PermDevicesManage, Handler: s.handleDeviceTagOverride("suppress")},
		{Method: "DELETE", Pattern: "/api/v1/devices/{id}/tags/{tag}/suppress", Perm: auth.PermDevicesManage, Handler: s.handleDeviceTagOverride("restore")},
		{Method: "POST", Pattern: "/api/v1/devices/{id}/tags/{tag}/manual", Perm: auth.PermDevicesManage, Handler: s.handleDeviceTagOverride("manual_add")},
		{Method: "DELETE", Pattern: "/api/v1/devices/{id}/tags/{tag}/manual", Perm: auth.PermDevicesManage, Handler: s.handleDeviceTagOverride("manual_remove")},
		{Method: "POST", Pattern: "/api/v1/devices/{id}/decommission", Perm: auth.PermDevicesManage, Handler: s.handleDecommissionDevice},

		{Method: "GET", Pattern: "/api/v1/scripts", Perm: auth.PermScriptsRead, Handler: s.handleListScripts},
		{Method: "POST", Pattern: "/api/v1/scripts", Perm: auth.PermScriptsManage, Handler: s.handleCreateScript},
		{Method: "GET", Pattern: "/api/v1/scripts/{id}", Perm: auth.PermScriptsRead, Handler: s.handleGetScript},
		{Method: "PATCH", Pattern: "/api/v1/scripts/{id}", Perm: auth.PermScriptsManage, Handler: s.handleUpdateScript},
		{Method: "DELETE", Pattern: "/api/v1/scripts/{id}", Perm: auth.PermScriptsManage, Handler: s.handleArchiveScript},
		{Method: "GET", Pattern: "/api/v1/scripts/{id}/versions", Perm: auth.PermScriptsRead, Handler: s.handleListScriptVersions},
		{Method: "POST", Pattern: "/api/v1/scripts/{id}/versions/{version}/restore", Perm: auth.PermScriptsManage, Handler: s.handleRestoreScriptVersion},
		{Method: "PUT", Pattern: "/api/v1/scripts/{id}/ai-clearance", Perm: auth.PermScriptsManage, Handler: s.handleSetScriptAIClearance, HumanOnly: true},
		{Method: "POST", Pattern: "/api/v1/scripts/{id}/dispatch", Perm: auth.PermScriptsExecute, Handler: s.handleDispatchJob},

		{Method: "POST", Pattern: "/api/v1/apps/deploy", Perm: auth.PermAppsDeploy, Handler: s.handleDeployApp},

		{Method: "GET", Pattern: "/api/v1/winget/search", Perm: auth.PermAppsRead, Handler: s.handleWingetSearch},
		{Method: "GET", Pattern: "/api/v1/app-packages", Perm: auth.PermAppsRead, Handler: s.handleListAppPackages},
		{Method: "POST", Pattern: "/api/v1/app-packages", Perm: auth.PermAppsManage, Handler: s.handleCreateAppPackage},
		{Method: "GET", Pattern: "/api/v1/app-packages/{id}", Perm: auth.PermAppsRead, Handler: s.handleGetAppPackage},
		{Method: "GET", Pattern: "/api/v1/app-packages/{id}/status", Perm: auth.PermAppsRead, Handler: s.handleAppPackageStatus},
		{Method: "PUT", Pattern: "/api/v1/app-packages/{id}", Perm: auth.PermAppsManage, Handler: s.handleUpdateAppPackage},
		{Method: "DELETE", Pattern: "/api/v1/app-packages/{id}", Perm: auth.PermAppsManage, Handler: s.handleArchiveAppPackage},

		{Method: "GET", Pattern: "/api/v1/deployment-rules", Perm: auth.PermAppsRead, Handler: s.handleListDeploymentRules},
		{Method: "POST", Pattern: "/api/v1/deployment-rules", Perm: auth.PermAppsManage, Handler: s.handleCreateDeploymentRule},
		{Method: "GET", Pattern: "/api/v1/deployment-rules/{id}", Perm: auth.PermAppsRead, Handler: s.handleGetDeploymentRule},
		{Method: "PUT", Pattern: "/api/v1/deployment-rules/{id}", Perm: auth.PermAppsManage, Handler: s.handleUpdateDeploymentRule},
		{Method: "DELETE", Pattern: "/api/v1/deployment-rules/{id}", Perm: auth.PermAppsManage, Handler: s.handleDeleteDeploymentRule},

		{Method: "GET", Pattern: "/api/v1/agent-releases", Perm: auth.PermDevicesRead, Handler: s.handleListReleases},
		{Method: "POST", Pattern: "/api/v1/agent-releases", Perm: auth.PermAgentUpdate, Handler: s.handleCreateRelease},
		{Method: "POST", Pattern: "/api/v1/agent-releases/{id}/binary", Perm: auth.PermAgentUpdate, Handler: s.handleUploadReleaseBinary},
		{Method: "POST", Pattern: "/api/v1/agent-releases/{id}/rollout", Perm: auth.PermAgentUpdate, Handler: s.handleRolloutRelease},
		{Method: "GET", Pattern: "/api/v1/agent-rollout", Perm: auth.PermDevicesRead, Handler: s.handleGetRollout},
		{Method: "POST", Pattern: "/api/v1/agent-rollout", Perm: auth.PermAgentUpdate, Handler: s.handleStartRollout},
		{Method: "POST", Pattern: "/api/v1/agent-rollout/{id}/pause", Perm: auth.PermAgentUpdate, Handler: s.handleRolloutAction("pause")},
		{Method: "POST", Pattern: "/api/v1/agent-rollout/{id}/resume", Perm: auth.PermAgentUpdate, Handler: s.handleRolloutAction("resume")},
		{Method: "POST", Pattern: "/api/v1/agent-rollout/{id}/cancel", Perm: auth.PermAgentUpdate, Handler: s.handleRolloutAction("cancel")},
		{Method: "GET", Pattern: "/api/v1/codesign", Perm: auth.PermDevicesRead, Handler: s.handleCodesignStatus},
		// Post-quantum status of server and fleet (read-only; tenant-wide
		// devices.read, checked in the handler).
		{Method: "GET", Pattern: "/api/v1/settings/pqc-status", Perm: auth.PermDevicesRead, Handler: s.handlePQCStatus},
		{Method: "GET", Pattern: "/api/v1/device-updates", Perm: auth.PermDevicesRead, Handler: s.handleListDeviceUpdates},
		{Method: "POST", Pattern: "/api/v1/agent-upgrades", Perm: auth.PermAgentUpdate, Handler: s.handleAgentUpgrade},
		{Method: "POST", Pattern: "/api/v1/devices/{id}/update-channel", Perm: auth.PermDevicesManage, Handler: s.handleSetDeviceUpdateChannel},

		// OS updates and upgrades: fleet build/version view, per-device
		// status, manual scan/install, and the automation policies.
		{Method: "GET", Pattern: "/api/v1/os-updates", Perm: auth.PermDevicesRead, Handler: s.handleListOSUpdates},
		{Method: "POST", Pattern: "/api/v1/os-updates/scan", Perm: auth.PermOSUpdatesInstall, Handler: s.handleOSUpdateScan},
		{Method: "POST", Pattern: "/api/v1/os-updates/install", Perm: auth.PermOSUpdatesInstall, Handler: s.handleOSUpdateInstall},
		{Method: "POST", Pattern: "/api/v1/os-updates/reboot", Perm: auth.PermOSUpdatesInstall, Handler: s.handleOSUpdateReboot},
		{Method: "GET", Pattern: "/api/v1/devices/{id}/os-updates", Perm: auth.PermDevicesRead, Handler: s.handleDeviceOSUpdates},
		{Method: "GET", Pattern: "/api/v1/os-update-policies", Perm: auth.PermDevicesRead, Handler: s.handleListOSUpdatePolicies},
		{Method: "POST", Pattern: "/api/v1/os-update-policies", Perm: auth.PermOSUpdatesManage, Handler: s.handleCreateOSUpdatePolicy},
		{Method: "GET", Pattern: "/api/v1/os-update-policies/{id}", Perm: auth.PermDevicesRead, Handler: s.handleGetOSUpdatePolicy},
		{Method: "PUT", Pattern: "/api/v1/os-update-policies/{id}", Perm: auth.PermOSUpdatesManage, Handler: s.handleUpdateOSUpdatePolicy},
		{Method: "DELETE", Pattern: "/api/v1/os-update-policies/{id}", Perm: auth.PermOSUpdatesManage, Handler: s.handleDeleteOSUpdatePolicy},

		{Method: "GET", Pattern: "/api/v1/jobs", Perm: auth.PermScriptsRead, Handler: s.handleListJobs},
		{Method: "GET", Pattern: "/api/v1/jobs/{id}", Perm: auth.PermScriptsRead, Handler: s.handleGetJob},
		{Method: "GET", Pattern: "/api/v1/jobs/{id}/output", Perm: auth.PermScriptsRead, Handler: s.handleGetJobOutput},

		{Method: "GET", Pattern: "/api/v1/schedules", Perm: auth.PermScriptsRead, Handler: s.handleListSchedules},
		{Method: "POST", Pattern: "/api/v1/schedules", Perm: auth.PermScriptsExecute, Handler: s.handleCreateSchedule},
		{Method: "GET", Pattern: "/api/v1/schedules/{id}", Perm: auth.PermScriptsRead, Handler: s.handleGetSchedule},
		{Method: "PUT", Pattern: "/api/v1/schedules/{id}", Perm: auth.PermScriptsExecute, Handler: s.handleUpdateSchedule},
		{Method: "DELETE", Pattern: "/api/v1/schedules/{id}", Perm: auth.PermScriptsExecute, Handler: s.handleDeleteSchedule},

		{Method: "GET", Pattern: "/api/v1/devices/{id}/inventory", Perm: auth.PermDevicesRead, Handler: s.handleGetInventory},
		{Method: "POST", Pattern: "/api/v1/devices/{id}/inventory/refresh", Perm: auth.PermDevicesManage, Handler: s.handleRefreshInventory},
		{Method: "GET", Pattern: "/api/v1/devices/{id}/software", Perm: auth.PermDevicesRead, Handler: s.handleDeviceSoftware},
		{Method: "GET", Pattern: "/api/v1/software", Perm: auth.PermDevicesRead, Handler: s.handleListSoftware},
		{Method: "GET", Pattern: "/api/v1/software/packages", Perm: auth.PermDevicesRead, Handler: s.handleListPackages},
		{Method: "GET", Pattern: "/api/v1/software/packages/devices", Perm: auth.PermDevicesRead, Handler: s.handleListPackageDevices},
		{Method: "POST", Pattern: "/api/v1/devices/{id}/software/refresh", Perm: auth.PermDevicesManage, Handler: s.handleRefreshSoftware},

		// Monitoring packs (docs/PACKS.md): the catalogue (built-in and
		// imported), assignments (the successor of policies), the per-device
		// effective view and health tree, and the fleet's rule states.
		{Method: "GET", Pattern: "/api/v1/packs", Perm: auth.PermPoliciesRead, Handler: s.handleListPacks},
		{Method: "GET", Pattern: "/api/v1/packs/{pack_id}", Perm: auth.PermPoliciesRead, Handler: s.handleGetPack},
		{Method: "GET", Pattern: "/api/v1/packs/{pack_id}/export", Perm: auth.PermPoliciesRead, Handler: s.handleExportPack},
		{Method: "GET", Pattern: "/api/v1/packs/{pack_id}/knowledge", Perm: auth.PermAlertsRead, Handler: s.handlePackKnowledge},
		{Method: "GET", Pattern: "/api/v1/packs/{pack_id}/reports", Perm: auth.PermPoliciesRead, Handler: s.handlePackReports},
		// Automatic tags: a pack's tags with fleet coverage and targets,
		// the tenant switch, and the role-based Agent setup.
		{Method: "GET", Pattern: "/api/v1/packs/{pack_id}/tags", Perm: auth.PermPoliciesRead, Handler: s.handlePackTags},
		{Method: "GET", Pattern: "/api/v1/packs/recommended-setup", Perm: auth.PermPoliciesRead, Handler: s.handleGetRecommendedSetup},
		{Method: "POST", Pattern: "/api/v1/packs/recommended-setup", Perm: auth.PermPoliciesManage, Handler: s.handleApplyRecommendedSetup},
		{Method: "GET", Pattern: "/api/v1/settings/packs", Perm: auth.PermPoliciesRead, Handler: s.handleGetPackSettings},
		{Method: "PUT", Pattern: "/api/v1/settings/packs", Perm: auth.PermPoliciesManage, Handler: s.handleUpdatePackSettings},
		// Pack reports: run over the recorded history (scope-checked inside).
		{Method: "GET", Pattern: "/api/v1/packs/{pack_id}/reports/{report_id}", Perm: auth.PermDevicesRead, Handler: s.handleRunPackReport},
		{Method: "GET", Pattern: "/api/v1/pack-reports", Perm: auth.PermDevicesRead, Handler: s.handleListPackReports},
		// Imported packs: import, update, delete (tenant-wide
		// policies.manage). Approving or rejecting a pack's scripts is a
		// person's decision: HumanOnly, API tokens refused, and it also
		// needs tenant-wide scripts.manage (checked in the handler).
		{Method: "POST", Pattern: "/api/v1/packs", Perm: auth.PermPoliciesManage, Handler: s.handleImportPack},
		{Method: "PUT", Pattern: "/api/v1/packs/{pack_id}", Perm: auth.PermPoliciesManage, Handler: s.handleUpdatePack},
		{Method: "DELETE", Pattern: "/api/v1/packs/{pack_id}", Perm: auth.PermPoliciesManage, Handler: s.handleDeletePack},
		{Method: "POST", Pattern: "/api/v1/packs/{pack_id}/approve", Perm: auth.PermPoliciesManage, Handler: s.handleApprovePack, HumanOnly: true},
		{Method: "POST", Pattern: "/api/v1/packs/{pack_id}/reject", Perm: auth.PermPoliciesManage, Handler: s.handleRejectPack, HumanOnly: true},
		{Method: "GET", Pattern: "/api/v1/pack-assignments", Perm: auth.PermPoliciesRead, Handler: s.handleListPackAssignments},
		{Method: "POST", Pattern: "/api/v1/pack-assignments", Perm: auth.PermPoliciesManage, Handler: s.handleCreatePackAssignment},
		{Method: "GET", Pattern: "/api/v1/pack-assignments/{id}", Perm: auth.PermPoliciesRead, Handler: s.handleGetPackAssignment},
		{Method: "PUT", Pattern: "/api/v1/pack-assignments/{id}", Perm: auth.PermPoliciesManage, Handler: s.handleUpdatePackAssignment},
		{Method: "DELETE", Pattern: "/api/v1/pack-assignments/{id}", Perm: auth.PermPoliciesManage, Handler: s.handleDeletePackAssignment},
		{Method: "GET", Pattern: "/api/v1/devices/{id}/effective-packs", Perm: auth.PermPoliciesRead, Handler: s.handleEffectivePacks},
		{Method: "GET", Pattern: "/api/v1/devices/{id}/pack-results", Perm: auth.PermDevicesRead, Handler: s.handleDevicePackResults},
		{Method: "GET", Pattern: "/api/v1/devices/{id}/pack-results/{pack_id}/{monitor_id}/output", Perm: auth.PermScriptsRead, Handler: s.handleDevicePackResultOutput},
		{Method: "GET", Pattern: "/api/v1/health/rules", Perm: auth.PermDevicesRead, Handler: s.handleFleetRuleStates},
		{Method: "GET", Pattern: "/api/v1/devices/{id}/rule-history", Perm: auth.PermDevicesRead, Handler: s.handleRuleHistory},

		{Method: "GET", Pattern: "/api/v1/alerts", Perm: auth.PermAlertsRead, Handler: s.handleListAlerts},
		{Method: "GET", Pattern: "/api/v1/alerts/{id}", Perm: auth.PermAlertsRead, Handler: s.handleGetAlert},
		{Method: "GET", Pattern: "/api/v1/alerts/{id}/knowledge", Perm: auth.PermAlertsRead, Handler: s.handleAlertKnowledge},
		{Method: "POST", Pattern: "/api/v1/alerts/{id}/ack", Perm: auth.PermAlertsManage, Handler: s.handleAckAlert},

		{Method: "GET", Pattern: "/api/v1/channels", Perm: auth.PermPoliciesRead, Handler: s.handleListChannels},
		{Method: "POST", Pattern: "/api/v1/channels", Perm: auth.PermPoliciesManage, Handler: s.handleCreateChannel},
		{Method: "PUT", Pattern: "/api/v1/channels/{id}", Perm: auth.PermPoliciesManage, Handler: s.handleUpdateChannel},
		{Method: "DELETE", Pattern: "/api/v1/channels/{id}", Perm: auth.PermPoliciesManage, Handler: s.handleDeleteChannel},

		// CloudManager: customer environments (from templates) on RMM-managed servers.
		// Host-side work runs as cloud tasks through the device's agent.
		{Method: "GET", Pattern: "/api/v1/cloud/summary", Perm: auth.PermCloudRead, Handler: s.handleCloudSummary},
		{Method: "GET", Pattern: "/api/v1/cloud/servers", Perm: auth.PermCloudRead, Handler: s.handleListCloudServers},
		{Method: "POST", Pattern: "/api/v1/cloud/servers", Perm: auth.PermCloudManage, Handler: s.handleCreateCloudServer},
		{Method: "GET", Pattern: "/api/v1/cloud/servers/{id}", Perm: auth.PermCloudRead, Handler: s.handleGetCloudServer},
		{Method: "PATCH", Pattern: "/api/v1/cloud/servers/{id}", Perm: auth.PermCloudManage, Handler: s.handleUpdateCloudServer},
		{Method: "DELETE", Pattern: "/api/v1/cloud/servers/{id}", Perm: auth.PermCloudManage, Handler: s.handleDeleteCloudServer},
		{Method: "POST", Pattern: "/api/v1/cloud/servers/{id}/probe", Perm: auth.PermCloudManage, Handler: s.handleCloudServerProbe},
		{Method: "POST", Pattern: "/api/v1/cloud/servers/{id}/cleanup", Perm: auth.PermCloudManage, Handler: s.handleCloudServerCleanup},
		{Method: "POST", Pattern: "/api/v1/cloud/servers/{id}/browse", Perm: auth.PermCloudManage, Handler: s.handleCloudServerBrowse},
		{Method: "POST", Pattern: "/api/v1/cloud/servers/{id}/discover", Perm: auth.PermCloudManage, Handler: s.handleCloudServerDiscover},
		{Method: "POST", Pattern: "/api/v1/cloud/servers/{id}/import", Perm: auth.PermCloudManage, Handler: s.handleCloudServerImport},
		{Method: "GET", Pattern: "/api/v1/cloud/servers/{id}/tasks", Perm: auth.PermCloudRead, Handler: s.handleListCloudServerTasks},
		{Method: "GET", Pattern: "/api/v1/cloud/tasks/{id}", Perm: auth.PermCloudRead, Handler: s.handleGetCloudTask},
		{Method: "GET", Pattern: "/api/v1/cloud/tenants", Perm: auth.PermCloudRead, Handler: s.handleListCloudTenants},
		{Method: "POST", Pattern: "/api/v1/cloud/tenants", Perm: auth.PermCloudManage, Handler: s.handleCreateCloudTenant},
		{Method: "GET", Pattern: "/api/v1/cloud/tenants/{id}", Perm: auth.PermCloudRead, Handler: s.handleGetCloudTenant},
		{Method: "POST", Pattern: "/api/v1/cloud/tenants/{id}/action", Perm: auth.PermCloudManage, Handler: s.handleCloudTenantAction},
		{Method: "DELETE", Pattern: "/api/v1/cloud/tenants/{id}", Perm: auth.PermCloudManage, Handler: s.handleDeleteCloudTenant},
		{Method: "GET", Pattern: "/api/v1/cloud/tenants/{id}/health", Perm: auth.PermCloudRead, Handler: s.handleCloudTenantHealth},
		{Method: "GET", Pattern: "/api/v1/cloud/templates", Perm: auth.PermCloudRead, Handler: s.handleListCloudTemplates},
		{Method: "POST", Pattern: "/api/v1/cloud/templates", Perm: auth.PermCloudManage, Handler: s.handleCreateCloudTemplate},
		{Method: "GET", Pattern: "/api/v1/cloud/templates/{id}", Perm: auth.PermCloudRead, Handler: s.handleGetCloudTemplate},
		{Method: "PUT", Pattern: "/api/v1/cloud/templates/{id}", Perm: auth.PermCloudManage, Handler: s.handleUpdateCloudTemplate},
		{Method: "DELETE", Pattern: "/api/v1/cloud/templates/{id}", Perm: auth.PermCloudManage, Handler: s.handleDeleteCloudTemplate},
		{Method: "GET", Pattern: "/api/v1/cloud/settings", Perm: auth.PermCloudRead, Handler: s.handleGetCloudSettings},
		{Method: "PUT", Pattern: "/api/v1/cloud/settings", Perm: auth.PermCloudManage, Handler: s.handleUpdateCloudSettings},
		// Clusters (shared proxy + public IP) and tenant host names.
		{Method: "GET", Pattern: "/api/v1/cloud/clusters", Perm: auth.PermCloudRead, Handler: s.handleListCloudClusters},
		{Method: "POST", Pattern: "/api/v1/cloud/clusters", Perm: auth.PermCloudManage, Handler: s.handleCreateCloudCluster},
		{Method: "GET", Pattern: "/api/v1/cloud/clusters/{id}", Perm: auth.PermCloudRead, Handler: s.handleGetCloudCluster},
		{Method: "PATCH", Pattern: "/api/v1/cloud/clusters/{id}", Perm: auth.PermCloudManage, Handler: s.handleUpdateCloudCluster},
		{Method: "DELETE", Pattern: "/api/v1/cloud/clusters/{id}", Perm: auth.PermCloudManage, Handler: s.handleDeleteCloudCluster},
		{Method: "POST", Pattern: "/api/v1/cloud/clusters/{id}/sync", Perm: auth.PermCloudManage, Handler: s.handleSyncCloudCluster},
		{Method: "POST", Pattern: "/api/v1/cloud/clusters/{id}/segmentation/check", Perm: auth.PermCloudRead, Handler: s.handleCheckCloudSegmentation},
		{Method: "POST", Pattern: "/api/v1/cloud/clusters/{id}/segmentation", Perm: auth.PermCloudManage, Handler: s.handleApplyCloudSegmentation},
		{Method: "GET", Pattern: "/api/v1/cloud/clusters/{id}/tasks", Perm: auth.PermCloudRead, Handler: s.handleListCloudClusterTasks},
		{Method: "POST", Pattern: "/api/v1/cloud/clusters/{id}/servers", Perm: auth.PermCloudManage, Handler: s.handleAddCloudClusterServer},
		{Method: "DELETE", Pattern: "/api/v1/cloud/clusters/{id}/servers/{serverId}", Perm: auth.PermCloudManage, Handler: s.handleRemoveCloudClusterServer},
		{Method: "GET", Pattern: "/api/v1/cloud/tenants/{id}/domains", Perm: auth.PermCloudRead, Handler: s.handleListCloudTenantDomains},
		{Method: "POST", Pattern: "/api/v1/cloud/tenants/{id}/domains", Perm: auth.PermCloudManage, Handler: s.handleCreateCloudTenantDomain},
		{Method: "POST", Pattern: "/api/v1/cloud/tenants/{id}/domains/{domainId}/verify", Perm: auth.PermCloudManage, Handler: s.handleVerifyCloudTenantDomain},
		{Method: "DELETE", Pattern: "/api/v1/cloud/tenants/{id}/domains/{domainId}", Perm: auth.PermCloudManage, Handler: s.handleDeleteCloudTenantDomain},
		// Moving / copying tenants between servers.
		{Method: "POST", Pattern: "/api/v1/cloud/migrations", Perm: auth.PermCloudManage, Handler: s.handleCreateCloudMigrations},
		{Method: "POST", Pattern: "/api/v1/cloud/migrations/preflight", Perm: auth.PermCloudManage, Handler: s.handlePreflightCloudMigrations},
		{Method: "GET", Pattern: "/api/v1/cloud/migrations", Perm: auth.PermCloudRead, Handler: s.handleListCloudMigrations},
		{Method: "GET", Pattern: "/api/v1/cloud/migrations/{id}", Perm: auth.PermCloudRead, Handler: s.handleGetCloudMigration},
		{Method: "POST", Pattern: "/api/v1/cloud/migrations/{id}/cancel", Perm: auth.PermCloudManage, Handler: s.handleCancelCloudMigration},
		{Method: "POST", Pattern: "/api/v1/cloud/migrations/{id}/cutover", Perm: auth.PermCloudManage, Handler: s.handleCutoverCloudMigration},
		{Method: "POST", Pattern: "/api/v1/cloud/migrations/{id}/abort", Perm: auth.PermCloudManage, Handler: s.handleAbortCloudMigration},
		// Backups: destinations and policies (Cloud Settings), per-tenant runs.
		{Method: "GET", Pattern: "/api/v1/cloud/backup/destinations", Perm: auth.PermCloudRead, Handler: s.handleListBackupDestinations},
		{Method: "POST", Pattern: "/api/v1/cloud/backup/destinations", Perm: auth.PermCloudManage, Handler: s.handleCreateBackupDestination},
		{Method: "PATCH", Pattern: "/api/v1/cloud/backup/destinations/{id}", Perm: auth.PermCloudManage, Handler: s.handleUpdateBackupDestination},
		{Method: "DELETE", Pattern: "/api/v1/cloud/backup/destinations/{id}", Perm: auth.PermCloudManage, Handler: s.handleDeleteBackupDestination},
		{Method: "POST", Pattern: "/api/v1/cloud/backup/destinations/{id}/test", Perm: auth.PermCloudManage, Handler: s.handleTestBackupDestination},
		{Method: "POST", Pattern: "/api/v1/cloud/backup/destinations/{id}/reveal-password", Perm: auth.PermCloudManage, Handler: s.handleBackupDestinationSecret},
		{Method: "GET", Pattern: "/api/v1/cloud/backup/policies", Perm: auth.PermCloudRead, Handler: s.handleListBackupPolicies},
		{Method: "POST", Pattern: "/api/v1/cloud/backup/policies", Perm: auth.PermCloudManage, Handler: s.handleCreateBackupPolicy},
		{Method: "PATCH", Pattern: "/api/v1/cloud/backup/policies/{id}", Perm: auth.PermCloudManage, Handler: s.handleUpdateBackupPolicy},
		{Method: "DELETE", Pattern: "/api/v1/cloud/backup/policies/{id}", Perm: auth.PermCloudManage, Handler: s.handleDeleteBackupPolicy},
		{Method: "PUT", Pattern: "/api/v1/cloud/tenants/{id}/backup-policy", Perm: auth.PermCloudManage, Handler: s.handleSetCloudTenantBackupPolicy},
		{Method: "PUT", Pattern: "/api/v1/cloud/tenants/{id}/customer", Perm: auth.PermCloudManage, Handler: s.handleSetCloudTenantCustomer},
		{Method: "PUT", Pattern: "/api/v1/cloud/tenants/{id}/links", Perm: auth.PermCloudManage, Handler: s.handleSetCloudTenantLinks},
		{Method: "GET", Pattern: "/api/v1/cloud/customers", Perm: auth.PermCloudRead, Handler: s.handleListCloudCustomerSettings},
		{Method: "GET", Pattern: "/api/v1/cloud/customers/{id}", Perm: auth.PermCloudRead, Handler: s.handleGetCloudCustomerSettings},
		{Method: "PUT", Pattern: "/api/v1/cloud/customers/{id}", Perm: auth.PermCloudManage, Handler: s.handleSetCloudCustomerSettings},
		{Method: "GET", Pattern: "/api/v1/cloud/tenants/{id}/backups", Perm: auth.PermCloudRead, Handler: s.handleListCloudTenantBackups},
		{Method: "POST", Pattern: "/api/v1/cloud/tenants/{id}/backup", Perm: auth.PermCloudManage, Handler: s.handleRunCloudTenantBackup},
		{Method: "POST", Pattern: "/api/v1/cloud/tenants/{id}/backups/{backupId}/ls", Perm: auth.PermCloudManage, Handler: s.handleListSnapshotFolder},
		{Method: "POST", Pattern: "/api/v1/cloud/tenants/{id}/backups/{backupId}/find", Perm: auth.PermCloudManage, Handler: s.handleFindInSnapshot},
		{Method: "POST", Pattern: "/api/v1/cloud/tenants/{id}/backups/{backupId}/restore-files", Perm: auth.PermCloudManage, Handler: s.handleRestoreFiles},
		{Method: "POST", Pattern: "/api/v1/cloud/tenants/{id}/restore", Perm: auth.PermCloudManage, Handler: s.handleRestoreCloudTenant},

		// Out-of-band hardware monitoring: collectors and BMC targets
		// (tenant-scope permission checked in-handler).
		{Method: "GET", Pattern: "/api/v1/collectors", Perm: auth.PermDevicesRead, Handler: s.handleListCollectors},
		{Method: "PATCH", Pattern: "/api/v1/collectors/{id}", Perm: auth.PermDevicesManage, Handler: s.handleUpdateCollector},
		{Method: "POST", Pattern: "/api/v1/collectors/{id}/revoke", Perm: auth.PermDevicesManage, Handler: s.handleRevokeCollector},
		{Method: "DELETE", Pattern: "/api/v1/collectors/{id}", Perm: auth.PermDevicesManage, Handler: s.handleDeleteCollector},
		{Method: "GET", Pattern: "/api/v1/bmc-targets", Perm: auth.PermDevicesRead, Handler: s.handleListBMCTargets},
		{Method: "POST", Pattern: "/api/v1/bmc-targets", Perm: auth.PermDevicesManage, Handler: s.handleCreateBMCTarget},
		{Method: "GET", Pattern: "/api/v1/bmc-targets/{id}", Perm: auth.PermDevicesRead, Handler: s.handleGetBMCTarget},
		{Method: "PATCH", Pattern: "/api/v1/bmc-targets/{id}", Perm: auth.PermDevicesManage, Handler: s.handleUpdateBMCTarget},
		{Method: "DELETE", Pattern: "/api/v1/bmc-targets/{id}", Perm: auth.PermDevicesManage, Handler: s.handleDeleteBMCTarget},
		{Method: "POST", Pattern: "/api/v1/bmc-targets/{id}/trust", Perm: auth.PermDevicesManage, Handler: s.handleTrustBMCCertificate},

		// Collector-facing (rmmcollector): enrollment token, then an
		// Ed25519 request signature; see collector_handlers.go.
		{Method: "POST", Pattern: "/collector/v1/enroll", Public: true, Handler: s.handleCollectorEnroll},
		{Method: "GET", Pattern: "/collector/v1/targets", Public: true, Handler: s.handleCollectorTargets},
		{Method: "POST", Pattern: "/collector/v1/snapshots", Public: true, Handler: s.handleCollectorSnapshots},

		// Agent-facing: no user session; each handler authenticates the
		// device itself (enrollment token / Ed25519 request signature).
		{Method: "POST", Pattern: "/agent/v1/enroll", Public: true, Handler: s.handleAgentEnroll},
		{Method: "POST", Pattern: "/agent/v1/stats", Public: true, Handler: s.handleAgentStats},
		{Method: "POST", Pattern: "/agent/v1/inventory", Public: true, Handler: s.handleAgentInventory},
		{Method: "POST", Pattern: "/agent/v1/discovery", Public: true, Handler: s.handleAgentDiscovery},
		{Method: "POST", Pattern: "/agent/v1/monitors", Public: true, Handler: s.handleAgentMonitors},
		{Method: "POST", Pattern: "/agent/v1/packs", Public: true, Handler: s.handleAgentPacks},
		{Method: "POST", Pattern: "/agent/v1/pack-results", Public: true, Handler: s.handleAgentPackResults},
		{Method: "GET", Pattern: "/agent/v1/releases/{id}/download", Public: true, Handler: s.handleAgentReleaseDownload},

		// Installer download: the latest agent binary for an os/arch, fetched
		// before a device has any identity (see handlePublicReleaseDownload).
		{Method: "GET", Pattern: "/releases/latest/{file}", Public: true, Handler: s.handlePublicReleaseDownload},
	}
}

// Handler builds the http.Handler with per-route auth middleware.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	for _, rt := range s.Routes() {
		h := rt.Handler
		switch {
		case !rt.Public:
			h = s.requireAuth(rt, h)
		case strings.HasPrefix(rt.Pattern, "/api/"):
			// Public dashboard endpoints (login) are browser-only: refuse
			// them from other origins too (login CSRF). Agent, collector
			// and release routes carry no cookie and stay open.
			h = s.requireSameOrigin(h)
		}
		mux.Handle(rt.Method+" "+rt.Pattern, securityHeaders(h))
	}
	return mux
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

// --- request context ---

type sessionInfo struct {
	TenantID  uuid.UUID
	UserID    uuid.UUID
	TokenHash []byte
	MFAPassed bool
}

type ctxKey int

const (
	ctxSession ctxKey = iota
	ctxIP
	// ctxVia marks requests replayed on a user's behalf by an in-process
	// caller (e.g. "assistant"); it is recorded in audit entry details.
	ctxVia
	// ctxAssistantConversation is the stored conversation an assistant
	// turn belongs to (a uuid.UUID), so a run proposal can be tied to it.
	ctxAssistantConversation
)

func sessionFrom(ctx context.Context) (*sessionInfo, bool) {
	si, ok := ctx.Value(ctxSession).(*sessionInfo)
	return si, ok
}

// enrollPerMinute is the per-address enrollment budget: enough for a
// mass rollout of a site behind one NAT address, while failed attempts
// are separately held to enrollFailLimiter.
const enrollPerMinute = 600

// clientIP is the address of the client behind r (see ClientIP).
func (s *Server) clientIP(r *http.Request) string {
	return s.ClientIP.IP(r)
}

// requireAuth authenticates the request (session cookie or bearer API
// token), builds the Principal with its grants, and pre-checks that the
// declared route permission is held somewhere. Handlers still perform
// the fine-grained scope check against the specific resource.
func (s *Server) requireAuth(rt Route, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), ctxIP, s.clientIP(r))

		if tok := bearerToken(r); tok != "" && auth.IsAPIToken(tok) {
			p, err := s.authAPIToken(ctx, tok)
			if err != nil {
				writeError(w, http.StatusUnauthorized, "invalid token")
				return
			}
			s.dispatch(w, r.WithContext(auth.WithPrincipal(ctx, p)), rt)
			return
		}

		cookie, err := r.Cookie(s.sessionCookieName())
		if err != nil || cookie.Value == "" {
			writeError(w, http.StatusUnauthorized, "authentication required")
			return
		}
		// The cookie is an ambient credential: state-changing requests
		// must come from the dashboard's own origin (RMM-07, csrf.go).
		if s.rejectCrossOrigin(w, r) {
			return
		}
		hash := auth.HashToken(cookie.Value)

		var sess store.AuthSession
		err = s.Store.System(ctx, func(tx pgx.Tx) error {
			var err error
			sess, err = store.LookupSession(ctx, tx, hash)
			return err
		})
		if err != nil {
			writeError(w, http.StatusUnauthorized, "authentication required")
			return
		}

		si := &sessionInfo{TenantID: sess.TenantID, UserID: sess.UserID, TokenHash: hash, MFAPassed: sess.MFAPassed}
		ctx = context.WithValue(ctx, ctxSession, si)

		if !sess.MFAPassed {
			if !rt.AllowPendingMFA {
				writeError(w, http.StatusUnauthorized, "mfa required")
				return
			}
			// Pending sessions get no grants.
			next(w, r.WithContext(ctx))
			return
		}

		p, err := s.principalForUser(ctx, sess.TenantID, sess.UserID)
		if err != nil {
			writeError(w, http.StatusUnauthorized, "authentication required")
			return
		}
		s.dispatch(w, r.WithContext(auth.WithPrincipal(ctx, p)), rt)
	}
}

func (s *Server) dispatch(w http.ResponseWriter, r *http.Request, rt Route) {
	if rt.Perm != PermSelf {
		p, _ := auth.PrincipalFrom(r.Context())
		if p == nil || !p.Has(rt.Perm) {
			writeError(w, http.StatusForbidden, "forbidden")
			return
		}
	}
	rt.Handler(w, r)
}

func (s *Server) principalForUser(ctx context.Context, tenantID, userID uuid.UUID) (*auth.Principal, error) {
	p := &auth.Principal{TenantID: tenantID, UserID: userID}
	err := s.Store.WithTenant(ctx, tenantID, func(tx pgx.Tx) error {
		u, err := store.GetUser(ctx, tx, userID)
		if err != nil {
			return err
		}
		if u.Status != "active" {
			return errors.New("user not active")
		}
		assignments, perms, err := store.GrantsForUser(ctx, tx, userID)
		if err != nil {
			return err
		}
		for i, a := range assignments {
			g := auth.Grant{Scope: auth.Scope{Type: auth.ScopeType(a.ScopeType)}}
			if a.ScopeID != nil {
				g.Scope.ID = *a.ScopeID
			}
			for _, ps := range perms[i] {
				g.Permissions = append(g.Permissions, auth.Permission(ps))
			}
			p.Grants = append(p.Grants, g)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return p, nil
}

func (s *Server) authAPIToken(ctx context.Context, token string) (*auth.Principal, error) {
	hash := auth.HashToken(token)
	var t store.AuthAPIToken
	err := s.Store.System(ctx, func(tx pgx.Tx) error {
		var err error
		t, err = store.LookupAPIToken(ctx, tx, hash)
		return err
	})
	if err != nil {
		return nil, err
	}
	if t.RevokedAt != nil || (t.ExpiresAt != nil && t.ExpiresAt.Before(time.Now())) {
		return nil, errors.New("token revoked or expired")
	}

	p := &auth.Principal{TenantID: t.TenantID, UserID: t.UserID, APITokenID: &t.TokenID}
	g := auth.Grant{Scope: auth.Scope{Type: auth.ScopeType(t.ScopeType)}}
	if t.ScopeID != nil {
		g.Scope.ID = *t.ScopeID
	}
	for _, ps := range t.Permissions {
		g.Permissions = append(g.Permissions, auth.Permission(ps))
	}
	p.Grants = []auth.Grant{g}

	// The token only works while its owner is still active.
	err = s.Store.WithTenant(ctx, t.TenantID, func(tx pgx.Tx) error {
		u, err := store.GetUser(ctx, tx, t.UserID)
		if err != nil {
			return err
		}
		if u.Status != "active" {
			return errors.New("owner not active")
		}
		return store.TouchAPIToken(ctx, tx, t.TokenID)
	})
	if err != nil {
		return nil, err
	}
	return p, nil
}

func bearerToken(r *http.Request) string {
	const prefix = "Bearer "
	h := r.Header.Get("Authorization")
	if len(h) > len(prefix) && h[:len(prefix)] == prefix {
		return h[len(prefix):]
	}
	return ""
}
