"use client";

import { usePathname, useRouter } from "next/navigation";
import { useEffect } from "react";

export default function AppAgentPairRedirectPage() {
  const pathname = usePathname();
  const router = useRouter();

  useEffect(() => {
    const segments = pathname.split("/").filter(Boolean);
    const code = segments[segments.length - 1] ?? "";
    const target = code
      ? `/oauth/authorize?mode=pairing&user_code=${encodeURIComponent(code)}`
      : "/oauth/authorize?mode=pairing";
    router.replace(target);
  }, [pathname, router]);

  return (
    <div className="flex min-h-dvh items-center justify-center bg-muted text-[14px] text-muted-foreground">
      Opening pairing confirmation…
    </div>
  );
}
