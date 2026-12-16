import { Clock, X } from "lucide-react";
import { Tooltip } from "../ui/Tooltip";
import { CloudHintLink } from "../cloudHints/CloudHintLink";

export interface SinceLastVisitRowProps {
  count: number;
  /** The list was capped, so more may have started. */
  atLeast: boolean;
  /** When the person last looked at the list, already formatted. */
  lastVisit: string;
  showingOnlyNew: boolean;
  onToggleOnlyNew: () => void;
  /** The Radar Cloud sentence. The caller decides (useCloudHintsEnabled, and no other Cloud line on the page). */
  cloud: boolean;
  onClose: () => void;
  onTurnOff: () => void;
}

// One row above the Issues list on a visit that has issues which started since
// the last one. Its own job is the count and a filter to those issues; the one
// Cloud sentence says what Radar can't do here: tell you as they start.
export function SinceLastVisitRow({ count, atLeast, lastVisit, showingOnlyNew, onToggleOnlyNew, cloud, onClose, onTurnOff }: SinceLastVisitRowProps) {
  const noun = count === 1 && !atLeast ? "issue" : "issues";
  return (
    <div role="note" aria-label="Issues since your last visit" className="flex flex-wrap items-center gap-x-3 gap-y-1.5 rounded-lg border border-theme-border bg-theme-surface px-3 py-2">
      <Clock className="h-4 w-4 shrink-0 text-theme-text-tertiary" aria-hidden />
      <p className="min-w-0 flex-1 text-sm text-theme-text-secondary">
        <span className="font-medium text-theme-text-primary">
          {atLeast ? "At least " : ""}{count} {noun} started since you last checked
        </span>{" "}
        ({lastVisit}).
        {cloud && (
          <>
            {" "}
            <span className="text-theme-text-tertiary">
              <CloudHintLink entry="since-last-visit" />{" "}
              can alert you when an issue starts.
            </span>
          </>
        )}
      </p>
      <div className="flex shrink-0 items-center gap-2">
        <button
          type="button"
          onClick={onToggleOnlyNew}
          aria-pressed={showingOnlyNew}
          className="whitespace-nowrap rounded-md border border-theme-border px-2 py-1 text-xs font-medium text-accent-text transition-colors hover:bg-theme-hover"
        >
          {showingOnlyNew ? "Show all issues" : count === 1 && !atLeast ? "Show only this one" : "Show only these"}
        </button>
        <button
          type="button"
          onClick={onTurnOff}
          className="whitespace-nowrap px-1 text-xs text-theme-text-tertiary transition-colors hover:text-theme-text-primary"
        >
          Don't show again
        </button>
        <Tooltip content="Hide until your next visit" delay={100} wrapperClassName="shrink-0">
          <button
            type="button"
            aria-label="Hide until your next visit"
            onClick={onClose}
            className="rounded-md p-1 text-theme-text-tertiary transition-colors hover:bg-theme-hover hover:text-theme-text-primary"
          >
            <X className="h-3.5 w-3.5" />
          </button>
        </Tooltip>
      </div>
    </div>
  );
}
