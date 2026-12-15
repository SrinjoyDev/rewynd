// The empty buffer's onboarding (prototype screen onboarding, states onboarding-first-run and
// onboarding-cleared; components onboarding-tabs and empty-state; REQ-070, NFR-014), in place of the
// list while the buffer holds nothing. It says what rewynd records and what the core listens on
// (meta's addresses, never hard-coded), and gives each stack the commands that start recording,
// each with a copy control. The list replaces it by itself when the first request is recorded.
// After a clear, its short form says so, with the full instructions one click away.
//
// The stacks are ARIA tabs (the WAI-ARIA Authoring Practices' tabs with automatic activation): the
// selected tab is the tablist's one tab stop; ArrowLeft and ArrowRight move and wrap, Home and End
// jump, and moving selects. Every panel is in the page, hidden but one, so each tab's aria-controls
// names an element. The Go tab runs the app under rewynd run like the others: REWYND-002 fixed the
// Go SDK under rewynd run, so the prototype's do-not-wrap warning is gone (REQ-070 criterion 1).

import type { ComponentChildren } from "preact";
import { useRef, useState } from "preact/hooks";
import type { Meta } from "../api/types.ts";
import { CopyButton } from "../components/CopyButton.tsx";
import { bufferEmpty } from "../state/connection.ts";
import { hostOf } from "./Shell.tsx";

export type StackId = "node" | "python" | "go" | "otel";
export type Step = { title: ComponentChildren; cmd: string; note?: ComponentChildren };
export type Stack = { id: StackId; label: string; steps: Step[] };

/** stacks are the onboarding's tabs and their steps (REQ-070 criterion 1); otlpHTTP is the core's OTLP/HTTP address, from meta. */
export function stacks(otlpHTTP: string): Stack[] {
  return [
    {
      id: "node",
      label: "Node.js",
      steps: [
        { title: "Install the CLI as a dev dependency", cmd: "npm i -D @rewynd/cli" },
        {
          title: "Start your dev server through rewynd",
          cmd: "rewynd run npm run dev",
          note: (
            <>
              Or your own command: <code>rewynd run -- node server.js</code>. pino, winston, bunyan and <code>console</code> logs are captured; set{" "}
              <code>REWYND_CAPTURE_CONSOLE=0</code> or <code>REWYND_CAPTURE_PARAMS=0</code> to turn those off.
            </>
          ),
        },
      ],
    },
    {
      id: "python",
      label: "Python",
      steps: [
        { title: "Install the Python package", cmd: "pip install rewynd" },
        { title: "Launch your app with the rewynd launcher", cmd: "rewynd-run uvicorn app:app", note: "The launcher records into the core this page is talking to." },
      ],
    },
    {
      id: "go",
      label: "Go",
      steps: [
        { title: "Add the Go SDK", cmd: "go get github.com/SrinjoyDev/rewynd/sdk/go" },
        {
          title: (
            <>
              Call <code>rewynd.Start(ctx)</code> at boot, then run your app through rewynd
            </>
          ),
          cmd: "rewynd run go run .",
          note: "Instrument handlers and queries with the standard OpenTelemetry packages (otelhttp, otelsql).",
        },
      ],
    },
    {
      id: "otel",
      label: "Any OpenTelemetry language",
      steps: [
        { title: "Wrap any OpenTelemetry-instrumented process", cmd: "rewynd run -- <command>" },
        { title: "Java, with the OpenTelemetry agent", cmd: "rewynd run -- java -javaagent:opentelemetry-javaagent.jar -jar app.jar" },
        { title: "Anything else: point its OTLP exporter here", cmd: `OTEL_EXPORTER_OTLP_ENDPOINT=http://${otlpHTTP}` },
      ],
    },
  ];
}

/** tabMove is the tab a key moves the selection to, from tab `at` of n (wrapping), or -1 for a key the tabs do not take. */
export function tabMove(key: string, at: number, n: number): number {
  switch (key) {
    case "ArrowRight":
      return (at + 1) % n;
    case "ArrowLeft":
      return (at - 1 + n) % n;
    case "Home":
      return 0;
    case "End":
      return n - 1;
    default:
      return -1;
  }
}

export function Onboarding({ meta, cleared }: { meta: Meta; cleared: boolean }) {
  const [open, setOpen] = useState(false);
  const full = !cleared || open;
  return (
    <>
      {cleared && (
        <div id="onb-cleared" class="onb-cleared" data-testid="onb-cleared">
          <h1 class="onb-h">Buffer cleared — waiting for the next request</h1>
          <p class="onb-p">Every service's recordings were removed. Saved baselines are untouched. The list returns by itself the moment something is recorded.</p>
          <button type="button" class="btn" aria-controls="onb-full" aria-expanded={open} data-testid="onb-show-setup" onClick={() => setOpen(!open)}>
            {open ? "Hide setup instructions" : "Show setup instructions"}
          </button>
        </div>
      )}
      <div id="onb-full" class="onb" hidden={!full} data-testid="onboarding">
        <div class="onb-intro">
          <h1 class="onb-h">Nothing recorded yet.</h1>
          <p class="onb-p">
            rewynd records each request and job your backend handles — its SQL with params, outbound calls, logs, exceptions, headers and body — and flags N+1 queries and
            slow requests. Start your app through rewynd and this page becomes the live list.
          </p>
          <ul class="listen" aria-label="Core listeners" data-testid="onb-listeners">
            <li>
              <span class="ok-mark" aria-hidden="true">
                ✓
              </span>
              <span>
                OTLP/HTTP listening on <span class="mono">{meta.otlp.http}</span>
              </span>
            </li>
            <li>
              {meta.otlp.grpc === null ? (
                <span>OTLP/gRPC is disabled</span>
              ) : (
                <>
                  <span class="ok-mark" aria-hidden="true">
                    ✓
                  </span>
                  <span>
                    OTLP/gRPC listening on <span class="mono">{meta.otlp.grpc}</span>
                  </span>
                </>
              )}
            </li>
            <li>
              <span class="ok-mark" aria-hidden="true">
                ✓
              </span>
              <span>
                Dashboard on <span class="mono">{hostOf(meta.ui_url)}</span> · nothing leaves this machine
              </span>
            </li>
          </ul>
        </div>
        <StackTabs stacks={stacks(meta.otlp.http)} />
        {bufferEmpty.value && (
          <p class="onb-wait" data-testid="onb-wait">
            <span class="wait-dot" aria-hidden="true" />
            Waiting for the first request… the list opens by itself, no reload.
          </p>
        )}
      </div>
    </>
  );
}

function StackTabs({ stacks }: { stacks: Stack[] }) {
  const [selected, setSelected] = useState<StackId>("node");
  const tabs = useRef<(HTMLButtonElement | null)[]>([]);
  const at = Math.max(0, stacks.findIndex((s) => s.id === selected));

  const onKeyDown = (e: KeyboardEvent) => {
    const to = tabMove(e.key, at, stacks.length);
    if (to < 0) return;
    // Taken here, so no page shortcut acts on the same key.
    e.preventDefault();
    setSelected(stacks[to]!.id);
    tabs.current[to]?.focus();
  };

  return (
    <div class="onb-tabs">
      <div class="tabs" role="tablist" aria-label="Your stack" onKeyDown={onKeyDown}>
        {stacks.map((s, i) => (
          <button
            key={s.id}
            ref={(el) => void (tabs.current[i] = el)}
            type="button"
            role="tab"
            id={`onb-tab-${s.id}`}
            aria-controls={`onb-pan-${s.id}`}
            aria-selected={s.id === selected}
            tabIndex={s.id === selected ? 0 : -1}
            data-testid="onb-tab"
            onClick={() => setSelected(s.id)}
          >
            {s.label}
          </button>
        ))}
      </div>
      {stacks.map((s) => (
        <div key={s.id} class="pan" role="tabpanel" id={`onb-pan-${s.id}`} aria-labelledby={`onb-tab-${s.id}`} hidden={s.id !== selected}>
          <ol class="steps">
            {s.steps.map((step) => (
              <li key={step.cmd}>
                <span class="step-t">{step.title}</span>
                <div class="cmd">
                  <code class="mono">{step.cmd}</code>
                  <CopyButton text={step.cmd} testid="onb-copy" />
                </div>
                {step.note !== undefined && <span class="step-n">{step.note}</span>}
              </li>
            ))}
          </ol>
        </div>
      ))}
    </div>
  );
}
