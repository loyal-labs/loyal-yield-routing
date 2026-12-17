import { createFileRoute } from "@tanstack/react-router";

import Source from "@/app/app/agents/page";

export const Route = createFileRoute("/app/agents/")({
  component: Source,
});
