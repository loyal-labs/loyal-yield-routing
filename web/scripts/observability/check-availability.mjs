import assert from "node:assert/strict";

const checks = [
  { name: "Web entry", url: "https://app.askloyal.com/app", contentType: "text/html" },
  {
    name: "ClickStack API",
    url: "https://observability.askloyal.com/api/health",
    contentType: "application/json",
    allowCloudflareAccessRedirect: true,
  },
];
const failures = [];
for (const { name, url, contentType, allowCloudflareAccessRedirect } of checks) {
  try {
    const response = await fetch(url, {
      signal: AbortSignal.timeout(15000),
      redirect: allowCloudflareAccessRedirect ? "manual" : "error",
    });
    if (allowCloudflareAccessRedirect && response.status === 302) {
      const location = response.headers.get("location") ?? "";
      const parsed = new URL(location);
      assert(
        parsed.protocol === "https:" &&
          parsed.hostname.endsWith(".cloudflareaccess.com") &&
          parsed.pathname.startsWith("/cdn-cgi/access/login/"),
        `${name}: unexpected redirect target ${location}`
      );
      console.log(`${name}: protected by Cloudflare Access`);
      continue;
    }
    assert.equal(response.status, 200, `${name}: HTTP ${response.status}`);
    assert(
      response.headers.get("content-type")?.includes(contentType),
      `${name}: unexpected response type`
    );
    const body = await response.text();
    assert(body.length > 0, `${name}: empty response`);
    console.log(`${name}: reachable`);
  } catch (error) {
    failures.push(`${name}: ${error.message}`);
  }
}
if (failures.length) {
  console.error(failures.join("\n"));
  process.exitCode = 1;
}
