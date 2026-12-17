import { createFileRoute } from "@tanstack/react-router";

import Source from "@/app/oauth/authorize/page";

export const Route = createFileRoute("/oauth/authorize/")({
  component: Source,
});
