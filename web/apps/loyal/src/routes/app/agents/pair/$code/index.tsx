import { createFileRoute } from "@tanstack/react-router";

import Source from "@/app/app/agents/pair/[code]/page";

export const Route = createFileRoute("/app/agents/pair/$code/")({
  component: Source,
});
