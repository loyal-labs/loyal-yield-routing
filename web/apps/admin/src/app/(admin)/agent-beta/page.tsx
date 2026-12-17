import { PageContainer } from "@/components/layout/page-container";
import { SectionHeader } from "@/components/layout/section-header";

import {
  AgentBetaManager,
  type AgentBetaPageProps,
} from "./agent-beta-manager";

export default function AgentBetaPage(props: AgentBetaPageProps) {
  return (
    <PageContainer>
      <SectionHeader
        title="Agent Beta Invites"
        breadcrumbs={[{ label: "Agent Beta Invites" }]}
      />
      <AgentBetaManager {...props} />
    </PageContainer>
  );
}
