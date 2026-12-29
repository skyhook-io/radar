# Project structure

Reference layout for the Radar repo. Use this when locating where a concern lives — most of the load-bearing detail is on the per-area sections inside `CLAUDE.md` (k8s caching, topology, MCP, error handling, renderers). This file is the directory map.

```
radar/
├── cmd/
│   ├── explorer/              # CLI entry point (main.go)
│   └── desktop/               # Desktop app entry point (Wails v2)
├── internal/
│   ├── app/                   # Application lifecycle management
│   ├── audit/                 # Radar-specific audit runner (cache → pkg/audit bridge)
│   ├── cnpg/                  # CNPG service: caller-scoped reads, actions, reports and log/activity interpretation
│   ├── config/                # Configuration management
│   ├── errorlog/              # Error logging utilities
│   ├── helm/                  # Helm client integration
│   │   ├── client.go          # Helm SDK wrapper
│   │   ├── handlers.go        # HTTP handlers for Helm operations
│   │   ├── hook_evidence.go   # Live Job/Pod/Event/log evidence for failed hooks
│   │   └── types.go           # Helm release types
│   ├── imageutil/             # Explicit image-tag parsing shared by app and integration observations
│   ├── integration/           # Shared read coverage, action contracts, scope helpers and bounded fan-out
│   ├── images/                # Container image analysis
│   │   ├── auth.go            # Registry authentication (pull secrets, ECR, GCR, ACR)
│   │   ├── handlers.go        # HTTP handlers for image inspection
│   │   ├── inspector.go       # Image filesystem extraction and caching
│   │   └── types.go           # Image metadata and filesystem types
│   ├── k8s/
│   │   ├── cache.go           # Singleton wrapper over pkg/k8score + Radar-specific extensions
│   │   ├── capabilities.go    # Cluster capability detection (probe-based RBAC gating)
│   │   ├── client.go          # K8s client initialization
│   │   ├── cluster_detection.go # GKE/EKS/AKS platform detection
│   │   ├── connection_state.go  # Connection state tracking
│   │   ├── context_manager.go   # Multi-context kubeconfig switching
│   │   ├── discovery.go       # API resource discovery for CRDs
│   │   ├── dynamic_cache.go   # CRD/dynamic resource support
│   │   ├── ephemeral.go       # Ephemeral/debug containers
│   │   ├── history.go         # Change history tracking
│   │   ├── fetch.go           # Resource fetching for AI/MCP consumers
│   │   ├── metrics.go         # Pod/node metrics collection
│   │   ├── metrics_history.go # Metrics history tracking
│   │   ├── problems.go        # Problem detection
│   │   ├── subsystems.go      # Cache subsystem management
│   │   ├── topology_adapter.go # Topology adaptation layer
│   │   ├── update.go          # Resource update/delete operations
│   │   └── workload.go        # Workload operations (restart, scale, rollback)
│   ├── mcp/                   # MCP (Model Context Protocol) server
│   │   ├── server.go          # MCP HTTP handler setup
│   │   ├── tools.go           # MCP tool definitions
│   │   ├── tools_helm.go      # Helm-specific MCP tools
│   │   ├── tools_gitops.go    # GitOps-specific MCP tools
│   │   ├── tools_workloads.go # Workload-specific MCP tools
│   │   └── resources.go       # MCP resource definitions
│   ├── opencost/              # OpenCost integration (cost analysis)
│   ├── podlogs/               # Shared Pod metadata, log snapshots and stream replay tracking
│   ├── prometheus/            # Prometheus client integration
│   ├── server/
│   │   ├── server.go          # chi router, main REST endpoints (SOURCE OF TRUTH for routes)
│   │   ├── yaml_preview.go    # Server-dry-run YAML review and Secret-safe predictions
│   │   ├── yaml_schemas.go    # Bounded connected-cluster OpenAPI schemas for YAML authoring
│   │   ├── sse.go             # Server-Sent Events broadcaster
│   │   ├── certificate.go     # TLS certificate parsing and expiry
│   │   ├── exec.go            # WebSocket pod terminal exec
│   │   ├── logs.go            # Pod logs streaming
│   │   ├── workload_logs.go   # Workload-level log aggregation
│   │   ├── portforward.go     # Port forwarding sessions
│   │   ├── resource_counts.go # Resource counting
│   │   ├── dashboard.go       # Dashboard summary endpoint
│   │   ├── workload_actions.go # Built-in workload and CronJob actions: scale, pause/resume, revisions/rollback, CronJob trigger/suspend/resume
│   │   ├── argo_handlers.go   # ArgoCD sync/refresh/terminate/suspend/resume/rollback/selective-sync
│   │   ├── flux_handlers.go   # FluxCD reconcile/suspend/resume/sync-with-source
│   │   ├── gitops_handlers.go # /api/gitops/tree + /api/gitops/insights handlers
│   │   ├── gitops_types.go    # Shared GitOps request/response types
│   │   ├── ai_handlers.go     # AI resource preview endpoints
│   │   └── traffic_handlers.go # Service mesh traffic flow handlers
│   ├── settings/              # Application settings management
│   ├── static/                # Embedded frontend files
│   ├── traffic/               # Service mesh traffic analysis
│   ├── updater/               # Binary self-update logic
│   └── version/               # Version information
├── pkg/
│   ├── ai/context/            # AI context minification for LLM-friendly output
│   ├── audit/                 # Shared cluster audit check engine (reusable by skyhook-connector)
│   ├── cnpg/                  # Pure CNPG declarations, identity, fencing and cron rules
│   ├── gitops/
│   │   ├── insights/          # Per-app diagnosis pipeline: issues + drift diff + recent events + plan + history
│   │   └── tree/              # GitOps resource tree builder for ArgoCD/FluxCD detail graphs
│   ├── k8score/               # Shared K8s caching layer (informers, listers, transforms)
│   ├── logs/                  # Log severity engine, diagnostic filtering, and shared severity fixture
│   ├── ownership/             # Caller-scoped owners, dependents and managers
│   ├── redaction/             # Secret redaction for logs, K8s resources, JSON, and prose
│   ├── relations/             # Declared, selector and composition families + field dispositions
│   ├── resourcecontext/       # Agent context from supplied family/ownership answers
│   ├── portforward/           # Port forwarding logic
│   ├── timeline/              # Timeline event storage (memory/SQLite/PostgreSQL)
│   └── topology/
│       ├── builder.go         # Topology graph construction
│       ├── certificates.go    # Certificate relationship detection
│       ├── memo.go            # 5s-TTL Memoizer wrapping deterministic Topology builds
│       ├── pod_grouping.go    # Pod grouping/collapsing logic
│       ├── relations_answer.go # Family/ownership projection for Related Resources and context
│       ├── relationships.go   # Graph relationship projection for retained graph consumers
│       └── types.go           # Node, edge, topology definitions
├── packages/k8s-ui/           # Shared UI package (@skyhook-io/k8s-ui)
│   └── src/
│       ├── components/
│       │   ├── audit/         # AuditCard, AuditAlerts, AuditFindingsTable
│       │   ├── resources/     # ResourcesView, resource-utils, renderers
│       │   ├── shared/        # ResourceRendererDispatch, ResourceActionsBar, EditableYamlView
│       │   ├── gitops/        # Argo/Flux badges + actions + tree graph + insights views
│       │   ├── workload/      # WorkloadView
│       │   ├── facts/         # Observed values with their sources: facts, certainty glyph, GitOps manager
│       │   ├── problems/      # Problems with where their evidence came from (callout, list, origin)
│       │   ├── cnpg/          # CloudNativePG workspace model + composed summaries
│       │   ├── timeline/      # Timeline shared components
│       │   ├── logs/          # Log viewer core
│       │   └── ui/            # Shared primitives, package-owned Monaco/YAML runtime, Problems + review
│       ├── hooks/             # useKeyboardShortcuts, useRefreshAnimation
│       ├── types/             # Shared TypeScript types
│       └── utils/             # Pure utilities (api-resources, format, icons, etc.)
├── web/                       # React frontend (embedded at build) — IS @skyhook-io/radar-app
│   ├── src/
│   │   ├── api/               # API client + SSE hooks + getApiBase/apiUrl/getWsUrl helpers
│   │   ├── components/
│   │   │   ├── dock/          # Bottom dock with terminal/logs tabs
│   │   │   ├── gitops/        # GitOps workspace: table+tile, filters, detail (Topology/Changes/Activity)
│   │   │   ├── helm/          # Helm release management UI
│   │   │   ├── home/          # Home/dashboard view
│   │   │   ├── logs/          # Logs viewer component
│   │   │   ├── portforward/   # Port forward manager
│   │   │   ├── resource/      # Single resource detail page
│   │   │   ├── resources/     # Resource list panels (thin wrappers over @skyhook-io/k8s-ui)
│   │   │   ├── workspace/     # Workspace screen layout, tables and notices (Capacity, CloudNativePG)
│   │   │   ├── cnpg/          # CloudNativePG workspace screens, actions, runtime
│   │   │   ├── audit/         # Cluster audit detail view
│   │   │   ├── cost/          # Cost tracking and visualization
│   │   │   ├── settings/      # Settings dialog
│   │   │   ├── shared/        # Namespace picker, YAML editor
│   │   │   ├── timeline/      # Timeline view (activity & changes)
│   │   │   ├── topology/      # Graph visualization
│   │   │   ├── traffic/       # Traffic flow visualization
│   │   │   ├── workspace/     # Shared workspace notices, empty states and table styles
│   │   │   ├── workload/      # Workload detail view
│   │   │   └── ui/            # Base shadcn/ui components
│   │   ├── integrations/      # Resource host adapters and workspace routing
│   │   ├── context/           # React contexts (connection, theme, context-switch)
│   │   ├── contexts/          # React contexts (capabilities)
│   │   ├── hooks/             # Custom React hooks
│   │   ├── integrations/      # App-private resource hosts and workspace route/screen composition
│   │   └── utils/             # Topology and utility helpers
│   └── package.json
├── deploy/                    # Docker, Helm, Krew configs
├── docs/                      # User + Claude-facing reference docs
├── scripts/                   # Release scripts + demo-cluster + visual-test orchestration
├── .github/                   # CI workflows, issue/PR templates, dependabot
└── Makefile
```

## Tech stack snapshot

**Backend:** Go 1.27+, client-go, chi, gorilla/websocket, helm.sh/helm/v3, cilium/cilium (Hubble), google/go-containerregistry, modernc.org/sqlite, `github.com/jackc/pgx/v5` (PostgreSQL timeline storage), modelcontextprotocol/go-sdk, wailsapp/wails/v2 (desktop), `go:embed` for frontend.

**Frontend:** React 19 + TypeScript, Vite, @xyflow/react + elkjs (graph), @xterm/* (terminal), @monaco-editor/react (YAML), shiki (syntax), @tanstack/react-query v5, react-router-dom, Tailwind CSS v4 + shadcn/ui (`@tailwindcss/vite` plugin), Lucide React (icons), `yaml`.

`go.mod` and `web/package.json` are the source of truth — this snapshot is for orientation only.
