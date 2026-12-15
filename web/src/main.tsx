import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import {
  QueryCache,
  QueryClient,
  QueryClientProvider,
} from "@tanstack/react-query";
import { BrowserRouter, Navigate, Route, Routes } from "react-router-dom";
import { ApiError } from "./api/client";
import { RequireAuth } from "./auth";
import { ThemeProvider } from "./theme";
import { AppShell } from "./AppShell";
import { LoginPage } from "./pages/LoginPage";
import { DashboardPage } from "./pages/DashboardPage";
import { DevicesPage } from "./pages/DevicesPage";
import { DeviceDetailPage } from "./pages/DeviceDetailPage";
import { ScriptsPage } from "./pages/ScriptsPage";
import { JobsPage } from "./pages/JobsPage";
import { SchedulesPage, HealthChecksPage } from "./pages/SchedulesPage";
import { SoftwarePage } from "./pages/SoftwarePage";
import { AppsPage } from "./pages/AppsPage";
import { DeploymentsPage } from "./pages/DeploymentsPage";
import { PackageDetailPage } from "./pages/PackageDetailPage";
import { UpdatesPage } from "./pages/UpdatesPage";
import { OSUpdatesPage } from "./pages/OSUpdatesPage";
import { OSUpdatePoliciesPage, OSUpdatePolicyEditPage } from "./pages/OSUpdatePoliciesPage";
import { UpdatesOverviewPage } from "./pages/UpdatesOverviewPage";
import { EnrollPage } from "./pages/EnrollPage";
import { CustomersPage } from "./pages/CustomersPage";
import { UsersPage } from "./pages/UsersPage";
import { TokensPage } from "./pages/TokensPage";
import { AuditPage } from "./pages/AuditPage";
import { ReportsPage } from "./pages/ReportsPage";
import { AlertsPage } from "./pages/AlertsPage";
import { PacksPage } from "./pages/PacksPage";
import { PackDetailPage } from "./pages/PackDetailPage";
import { PackAssignmentEditPage } from "./pages/PackAssignmentEditPage";
import { HardwarePage } from "./pages/HardwarePage";
import { SettingsPage } from "./pages/SettingsPage";
import { VersionPage } from "./pages/VersionPage";
import { CloudDashboardPage } from "./pages/cloud/CloudDashboardPage";
import { CloudServersPage } from "./pages/cloud/CloudServersPage";
import { CloudClustersPage } from "./pages/cloud/CloudClustersPage";
import { CloudClusterDetailPage } from "./pages/cloud/CloudClusterDetailPage";
import { CloudSegmentationWizard } from "./pages/cloud/CloudSegmentationWizard";
import { CloudServerDetailPage } from "./pages/cloud/CloudServerDetailPage";
import { CloudTenantsPage } from "./pages/cloud/CloudTenantsPage";
import { CloudMigrationsPage } from "./pages/cloud/CloudMigrationsPage";
import { CloudSettingsPage } from "./pages/cloud/CloudSettingsPage";
import { CloudTemplateEditPage, CloudTemplatesPage } from "./pages/cloud/CloudTemplatesPage";
import "./styles.css";

const queryClient = new QueryClient({
  queryCache: new QueryCache({
    onError: (error, query) => {
      // Any 401 means the session is gone; re-check /auth/me so RequireAuth
      // redirects to /login.
      if (
        error instanceof ApiError &&
        error.status === 401 &&
        query.queryKey[0] !== "me"
      ) {
        void queryClient.invalidateQueries({ queryKey: ["me"] });
      }
    },
  }),
});

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <ThemeProvider>
      <QueryClientProvider client={queryClient}>
        <BrowserRouter>
          <Routes>
            <Route path="/login" element={<LoginPage />} />
            <Route
              element={
                <RequireAuth>
                  <AppShell />
                </RequireAuth>
              }
            >
              <Route path="/dashboard" element={<DashboardPage />} />
              <Route path="/devices" element={<DevicesPage />} />
              <Route path="/devices/:id" element={<DeviceDetailPage />} />
              <Route path="/software" element={<SoftwarePage />} />
              <Route path="/scripts" element={<ScriptsPage />} />
              <Route path="/jobs" element={<JobsPage />} />
              <Route path="/schedules" element={<SchedulesPage />} />
              <Route path="/health-checks" element={<HealthChecksPage />} />
              <Route path="/deployments" element={<DeploymentsPage />} />
              <Route path="/deployments/packages/:id" element={<PackageDetailPage />} />
              <Route path="/apps" element={<AppsPage />} />
              <Route path="/update-overview" element={<UpdatesOverviewPage />} />
              <Route path="/os-updates" element={<OSUpdatesPage />} />
              <Route path="/os-update-automation" element={<OSUpdatePoliciesPage />} />
              <Route path="/os-update-automation/:id" element={<OSUpdatePolicyEditPage />} />
              <Route path="/updates" element={<UpdatesPage />} />
              <Route path="/enroll" element={<EnrollPage />} />
              <Route path="/hardware" element={<HardwarePage />} />
              <Route path="/customers" element={<CustomersPage />} />
              <Route path="/cloud/customers" element={<CustomersPage />} />
              <Route path="/users" element={<UsersPage />} />
              <Route path="/tokens" element={<TokensPage />} />
              <Route path="/audit" element={<AuditPage />} />
              <Route path="/reports" element={<ReportsPage />} />
              <Route path="/alerts" element={<AlertsPage />} />
              <Route path="/packs" element={<PacksPage />} />
              <Route path="/packs/assignments/new" element={<PackAssignmentEditPage />} />
              <Route path="/packs/assignments/:id" element={<PackAssignmentEditPage />} />
              <Route path="/packs/:packId" element={<PackDetailPage />} />
              {/* Monitoring policies became pack assignments (docs/PACKS.md). */}
              <Route path="/policies" element={<Navigate to="/packs" replace />} />
              <Route path="/settings" element={<SettingsPage />} />
              <Route path="/version" element={<VersionPage />} />
              {/* CloudManager app (top-bar tab) */}
              <Route path="/cloud" element={<CloudDashboardPage />} />
              <Route path="/cloud/servers" element={<CloudServersPage />} />
              <Route path="/cloud/servers/:id" element={<CloudServerDetailPage />} />
              <Route path="/cloud/clusters" element={<CloudClustersPage />} />
              <Route path="/cloud/clusters/:id" element={<CloudClusterDetailPage />} />
              <Route path="/cloud/clusters/:id/segmentation" element={<CloudSegmentationWizard />} />
              <Route path="/cloud/tenants" element={<CloudTenantsPage />} />
              <Route path="/cloud/migrations" element={<CloudMigrationsPage />} />
              <Route path="/cloud/templates" element={<CloudTemplatesPage />} />
              <Route path="/cloud/templates/:id" element={<CloudTemplateEditPage />} />
              <Route path="/cloud/settings" element={<CloudSettingsPage />} />
            </Route>
            <Route path="*" element={<Navigate to="/dashboard" replace />} />
          </Routes>
        </BrowserRouter>
      </QueryClientProvider>
    </ThemeProvider>
  </StrictMode>,
);
