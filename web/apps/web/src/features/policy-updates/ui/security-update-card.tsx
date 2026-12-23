import { ThemedIcon } from "@/components/wallet-workspace/facelift/themed-icon";

// "Required security update" warning under the balance (Figma 1502:98972).
// Wide panes move the button to the right, as the other workspace rows do.
export function SecurityUpdateCard({
  onReview,
  policyCount,
}: {
  onReview: () => void;
  policyCount: number;
}) {
  return (
    <section
      aria-label="Required security update"
      className="flex w-full items-start rounded-3xl bg-destructive/[0.08] px-4"
    >
      <ThemedIcon
        className="mt-3 mr-3 size-7 text-destructive"
        src="/wallet-workspace/facelift/icon-warning-triangle.svg"
      />
      <div className="flex min-w-0 flex-1 flex-col items-start gap-3 py-4 min-[796px]:flex-row min-[796px]:items-center">
        <div className="min-w-0 flex-1">
          <p className="font-medium text-[16px] text-foreground leading-5 tracking-[-0.176px]">
            Required security update
          </p>
          <p className="mt-0.5 text-[13px] text-muted-foreground leading-4">
            {policyCount} onchain{" "}
            {policyCount === 1 ? "policy has" : "policies have"} been updated.
            Sign the transactions in your wallet to apply the latest versions
          </p>
        </div>
        <button
          className="t-hover shrink-0 rounded-full bg-primary px-4 py-2.5 font-medium text-[13px] text-white leading-4 hover:bg-primary/90"
          onClick={onReview}
          type="button"
        >
          Review and sign
        </button>
      </div>
    </section>
  );
}
