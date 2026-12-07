// Category content renderer for Settings v2 (#23352, #23508, #24153):
// Routes all 18 Settings v2 categories and in-place subpages to their polished pages
// while preserving lazy boundaries for heavy tabs.
import type { IntegrationsRoute, IntegrationView } from "../../lib/settings-href";
import type { ModelsPage } from "../settings/models-pages";
import type { SettingsSection } from "../settings/nav";
import { ShortcutSettings } from "../settings/ShortcutSettings";
import { AgentsPage } from "./AgentsPage";
import { AppearancePage } from "./AppearancePage";
import { AssistantPage } from "./AssistantPage";
import { AutomationPage } from "./AutomationPage";
import { GeneralPage } from "./GeneralPage";
import { KnowledgePage } from "./KnowledgePage";
import { MemoryPage } from "./MemoryPage";
import { ModelsPageV2 } from "./ModelsPageV2";
import { NotificationsPage } from "./NotificationsPage";
import { PermissionsPage } from "./PermissionsPage";
import { RepositoriesPage } from "./RepositoriesPage";
import { SkillsPage } from "./SkillsPage";
import { DevicesPage, HubPage, IntegrationsPage, LabsPage, ModulesPage } from "./SystemIntegrationsPages";
import type { V2CategoryId, V2ModuleSubpageMeta } from "./registry";

export interface CategoryContentProps {
  category: V2CategoryId;
  sub: string | null;
  activeModuleSub: V2ModuleSubpageMeta | null;
  isRecoverySubpage: boolean;
  modelsPage: ModelsPage;
  agentSection: SettingsSection | null;
  manager: string | undefined;
  linkedManager: string | undefined;
  search: string;
  phone: boolean;
  integration: IntegrationsRoute | undefined;
  integrationsSplit: boolean;
  parentView: IntegrationView | undefined;
  onNavigate: (cat: V2CategoryId, opts?: { sub?: string | null; view?: ModelsPage; anchor?: string }) => void;
  onOpenIntegration: (next: IntegrationsRoute, action?: "push" | "replace" | "root", conflictingHref?: string, anchor?: string) => void;
  onGoBack: () => void;
  onPageWide: (wide: boolean) => void;
  onOpenSettingsUrl: (url: string, owner?: string) => void;
}

export function CategoryContent({
  category,
  sub,
  activeModuleSub,
  isRecoverySubpage,
  modelsPage,
  agentSection,
  manager,
  linkedManager,
  search,
  phone,
  integration,
  integrationsSplit,
  parentView,
  onNavigate,
  onOpenIntegration,
  onGoBack,
  onPageWide,
  onOpenSettingsUrl,
}: CategoryContentProps) {
  switch (category) {
    case "general":
      return <GeneralPage onModel={() => onNavigate("models", { sub: "translate", view: "uses" })} />;
    case "appearance":
      return <AppearancePage />;
    case "notifications":
      return <NotificationsPage />;
    case "shortcuts":
      return <ShortcutSettings />;
    case "assistant":
      return <AssistantPage manager={linkedManager} onIntegrations={() => onNavigate("integrations")} />;
    case "memory":
      return (
        <MemoryPage
          manager={linkedManager}
          onOpenPermissions={() => onNavigate("safety", { anchor: "safety-approvals" })}
        />
      );
    case "knowledge":
      return <KnowledgePage manager={linkedManager} />;
    case "automation":
      return (
        <AutomationPage
          manager={linkedManager}
          onTriageModel={() => onNavigate("models", { sub: "agent.triage", view: "uses" })}
          onOpenTaskWorkspace={() => onNavigate("modules", { sub: "task-workspace" })}
        />
      );
    case "safety":
      return <PermissionsPage manager={linkedManager} />;
    case "models":
      return (
        <ModelsPageV2
          requested={modelsPage}
          manager={manager}
          linkedManager={linkedManager}
          purpose={sub}
          onNavigate={onNavigate}
        />
      );
    case "agents":
      return <AgentsPage section={agentSection} />;
    case "repositories":
      return <RepositoriesPage manager={linkedManager} />;
    case "skills":
      return <SkillsPage manager={linkedManager} />;
    case "integrations":
      return (
        <IntegrationsPage
          integration={integration}
          integrationsSplit={integrationsSplit}
          phone={phone}
          parentView={parentView}
          search={search}
          onGoBack={onGoBack}
          onOpenIntegration={onOpenIntegration}
          onPageWide={onPageWide}
          onOpenSettingsUrl={onOpenSettingsUrl}
        />
      );
    case "modules":
      return (
        <ModulesPage
          activeModuleSub={activeModuleSub}
          linkedManager={linkedManager}
          onOpenModule={(modId) => onNavigate("modules", { sub: modId })}
          onBackToModules={() => onNavigate("modules")}
        />
      );
    case "devices":
      return <DevicesPage onNavigate={(cat) => onNavigate(cat)} />;
    case "hub":
      return (
        <HubPage
          isRecoverySubpage={isRecoverySubpage}
          onOpenRecovery={() => onNavigate("hub", { sub: "recovery" })}
          onBackToHub={() => onNavigate("hub")}
        />
      );
    case "labs":
      return <LabsPage />;
    default:
      return null;
  }
}
