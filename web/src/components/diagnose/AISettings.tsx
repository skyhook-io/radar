// The agent/model/effort controls + a clear-history action for the Settings
// "AI investigations" tab. Controlled by the dialog: it edits a STAGED draft committed
// on Save (like the rest of Settings), not on every keystroke. The heading,
// description, and Save button live in the dialog so this tab matches the other
// Settings tabs' layout — this renders only the controls (no card, no heading).
import { useState } from "react";
import { Trash2 } from "lucide-react";
import {
  clearHistory,
  formatTurnTimeout,
  parseTurnTimeoutMinutes,
  type AgentInfo,
  type ExecutionProfile,
} from "../../api/diagnose";
import { AgentControls } from "./parts";

export interface AIDraft {
  agent: string;
  profile: ExecutionProfile;
  model: string;
  effort: string;
  /** Empty uses the server default; otherwise whole minutes. */
  turnTimeoutMinutes: string;
}

function TurnTimeoutField({
  value,
  onChange,
  defaultSeconds,
}: {
  value: string;
  onChange: (value: string) => void;
  defaultSeconds: number | null;
}) {
  const parsed = parseTurnTimeoutMinutes(value);
  const defaultLabel = formatTurnTimeout(defaultSeconds);
  return (
    <div>
      <label
        htmlFor="ai-turn-timeout-minutes"
        className="mb-1.5 block text-[11px] font-medium uppercase tracking-wide text-theme-text-tertiary"
      >
        Turn timeout (minutes)
      </label>
      <div className="flex items-center gap-2">
        <input
          id="ai-turn-timeout-minutes"
          type="number"
          min={1}
          max={1440}
          step={1}
          inputMode="numeric"
          value={value}
          aria-invalid={parsed.error ? true : undefined}
          onChange={(e) => onChange(e.target.value)}
          placeholder={defaultLabel || "Server default"}
          className="w-28 rounded-md border border-theme-border bg-theme-field px-2 py-1.5 text-xs text-theme-text-primary placeholder:text-theme-text-tertiary"
        />
        <span className="text-xs text-theme-text-tertiary">
          minutes per turn
        </span>
      </div>
      <p className="mt-1 text-[11px] leading-snug text-theme-text-tertiary">
        For investigations started in this browser tab. Empty uses the server
        default{defaultLabel ? ` (${defaultLabel})` : ""}. A run started with an
        explicit limit keeps it for follow-up and automatic verification turns;
        existing runs are not changed.
      </p>
      {parsed.error && (
        <p role="alert" className="mt-1 text-[11px] font-medium text-red-400">
          {parsed.error}
        </p>
      )}
    </div>
  );
}

// ClearHistoryRow is an immediate action (not part of the staged draft): a
// two-step confirm button that wipes finished investigations from the local
// history DB. Live investigations survive.
function ClearHistoryRow({
  hosted,
  agentLabel,
  onCleared,
}: {
  hosted: boolean;
  agentLabel: string;
  onCleared: () => void;
}) {
  const [confirming, setConfirming] = useState(false);
  const [state, setState] = useState<"idle" | "busy" | "done" | "error">(
    "idle",
  );
  const run = () => {
    setState("busy");
    clearHistory()
      .then(() => {
        setState("done");
        setConfirming(false);
        onCleared();
      })
      .catch(() => setState("error"));
  };
  return (
    <div className="mt-3 flex items-center justify-between gap-2 border-t border-theme-border/60 pt-3">
      <p className="text-[11px] leading-snug text-theme-text-tertiary">
        {hosted ? (
          `${agentLabel} stores private, organization-shared, and automatic investigation transcripts so history survives restarts.`
        ) : (
          <>
            Investigation transcripts are kept on this machine (
            <code className="font-mono">~/.radar</code>) so history survives
            restarts.
          </>
        )}
        {state === "done" && (
          <span className="ml-1 font-medium text-theme-text-secondary">
            History cleared.
          </span>
        )}
        {state === "error" && (
          <span className="ml-1 font-medium text-red-400">
            Couldn&apos;t clear history.
          </span>
        )}
        {hosted && confirming && state === "idle" && (
          <span className="ml-1 font-medium text-red-400">
            This permanently deletes every member&apos;s investigations for this
            cluster — private, organization-shared, and automatic.
          </span>
        )}
      </p>
      {confirming ? (
        <div className="flex shrink-0 items-center gap-1.5">
          <button
            onClick={() => setConfirming(false)}
            className="rounded-md border border-theme-border px-2 py-1 text-xs text-theme-text-secondary hover:bg-theme-hover"
          >
            Cancel
          </button>
          <button
            onClick={run}
            disabled={state === "busy"}
            className="rounded-md border border-red-500/40 bg-red-500/10 px-2 py-1 text-xs font-medium text-red-400 hover:bg-red-500/20 disabled:opacity-50"
          >
            Clear all history
          </button>
        </div>
      ) : (
        <button
          onClick={() => {
            setState("idle");
            setConfirming(true);
          }}
          className="flex shrink-0 items-center gap-1 rounded-md border border-theme-border px-2 py-1 text-xs text-theme-text-secondary hover:bg-theme-hover hover:text-theme-text-primary"
        >
          <Trash2 className="h-3 w-3" />
          Clear history…
        </button>
      )}
    </div>
  );
}

export function AISettingsSection({
  available,
  agents,
  hosted,
  agentLabel,
  draft,
  defaultTurnTimeoutSeconds,
  onChange,
  onHistoryCleared,
}: {
  available: boolean;
  agents: AgentInfo[];
  hosted: boolean;
  agentLabel: string;
  draft: AIDraft;
  defaultTurnTimeoutSeconds: number | null;
  onChange: (patch: Partial<AIDraft>) => void;
  onHistoryCleared: () => void;
}) {
  if (!available || agents.length === 0) return null;
  return (
    <>
      {hosted ? (
        // The agent, its model, and how it runs are all fixed by the host — none
        // of the local BYO-agent knobs apply, so there's nothing to configure.
        <p className="text-xs leading-snug text-theme-text-tertiary">
          {agentLabel} manages the model and how it runs — there&apos;s nothing
          to configure here.
        </p>
      ) : (
        <>
          <AgentControls
            agents={agents}
            selectedAgent={draft.agent}
            // Model + effort are agent-specific; reset them when the agent changes.
            onSelectAgent={(a) => {
              const nextProfile = agents.find((agent) => agent.name === a)
                ?.profiles?.[0];
              onChange({
                agent: a,
                profile: nextProfile ?? draft.profile,
                model: "",
                effort: "",
              });
            }}
            profile={draft.profile}
            onSetProfile={(v) => onChange({ profile: v })}
            model={draft.model}
            onSetModel={(v) => onChange({ model: v })}
            effort={draft.effort}
            onSetEffort={(v) => onChange({ effort: v })}
          />
          {defaultTurnTimeoutSeconds !== null && (
            <div className="mt-3">
              <TurnTimeoutField
                value={draft.turnTimeoutMinutes}
                onChange={(value) => onChange({ turnTimeoutMinutes: value })}
                defaultSeconds={defaultTurnTimeoutSeconds}
              />
            </div>
          )}
        </>
      )}
      <ClearHistoryRow
        hosted={hosted}
        agentLabel={agentLabel}
        onCleared={onHistoryCleared}
      />
    </>
  );
}
