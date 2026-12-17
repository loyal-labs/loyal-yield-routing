import { createFileRoute } from "@tanstack/react-router";

import Source from "@/app/app/agent-approve/[intentId]/page";

export const Route = createFileRoute("/app/agent-approve/$intentId/")({
  component: Source,
});
