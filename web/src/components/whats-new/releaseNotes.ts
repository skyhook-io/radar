import type { LucideIcon } from 'lucide-react'
import type { AssetImport } from '@skyhook-io/k8s-ui/utils/asset-url'
import { Activity, BellOff, Bot, Boxes, Braces, Bug, ChartLine, CircleArrowUp, Cpu, Database, Download, GitBranch, GitCommitHorizontal, GitCompareArrows, HardDrive, History, Hourglass, Layers, LayoutDashboard, Link2, MessageCircleQuestionMark, Network, RefreshCcw, Scale, ScanSearch, ScrollText, Search, ShieldAlert, SlidersHorizontal, Undo2, Zap } from 'lucide-react'
import { compareVersions } from '../../utils/version'
import architectureLight from '../../assets/whats-new/architecture-light.webp'
import architectureDark from '../../assets/whats-new/architecture-dark.webp'

export interface ReleaseHighlight {
  id: string
  icon: LucideIcon
  title: string
  /**
   * Shown on a grid card, so at most 150 characters. Read next to other
   * releases' highlights, so it must stand on its own.
   */
  description: string
  /**
   * Fuller copy for when this highlight leads the dialog. Only a release's
   * top highlight can ever lead (every other one scores at or below it), so
   * only that one may set it.
   */
  leadDescription?: string
  /** Only the leading highlight gets an image. The viewBox frames the relevant part of the screenshot in source pixels. */
  leadImage?: { light: AssetImport; dark: AssetImport; alt: string; viewBox: string }
  /**
   * 1-10, comparable across releases: it decides which highlights a user who
   * skipped releases sees, and whether the dialog opens by itself.
   *   9-10  a new capability that defines the release
   *   7-8   a solid feature a typical user would go try now
   *   4-6   a useful improvement
   *   1-3   polish
   * Most highlights are not 9s. When every card is a 7, every release
   * interrupts the user, which is what the score exists to prevent.
   */
  importance: number
  /** In-app route the highlight's call to action opens. */
  path?: string
  cta?: string
}

export interface ReleaseNotes {
  version: string
  highlights: ReleaseHighlight[]
  improvements: string[]
}

export const CHANGELOG_URL = 'https://radarhq.io/changelog'

// Read .agents/skills/whats-new/SKILL.md before authoring or regrouping notes.
// One entry per release that has something to announce. A user sees the
// entries for the releases they haven't seen yet, composed into one dialog, so
// a patch upgrade, or one that skips releases, still gets them. Every minor and
// major release must have its own entry: scripts/check-whats-new.sh refuses to
// release one without it.
export const RELEASE_NOTES: ReleaseNotes[] = [
  {
    version: 'v1.25.0',
    highlights: [
      {
        id: 'topology-architecture',
        icon: Network,
        title: 'Map your services in Architecture (beta)',
        description: 'Topology groups related workloads, maps routes and inferred connections, and overlays live traffic when available.',
        leadDescription: 'Architecture replaces Network Flow in Topology. Trace routes and inferred connections, overlay live traffic when available, and select a service to see its Kubernetes resources.',
        leadImage: {
          light: architectureLight,
          dark: architectureDark,
          alt: 'Example service map showing traffic from the storefront through checkout to payment and shipping.',
          viewBox: '412 426 2520 1092',
        },
        importance: 9,
        path: '/topology?mode=architecture',
        cta: 'Open Architecture',
      },
      {
        id: 'gpu-activity-history',
        icon: ChartLine,
        title: 'Track GPU use over time',
        description: 'With Prometheus scraping DCGM Exporter, chart GPU compute and memory on Nodes and workloads. Sort by live readings in the GPUs workspace.',
        importance: 7,
      },
      {
        id: 'gateway-listener-failures',
        icon: Link2,
        title: 'Find failing Gateway listeners',
        description: 'Radar flags failing listeners in Issues even when the Gateway looks healthy. Open the Gateway to see rejected routes and the reasons reported.',
        importance: 7,
      },
      {
        id: 'log-viewer-improvements',
        icon: ScrollText,
        title: 'Logs hide recognized secrets by default',
        description: 'Live logs use the selected range. When a container restarts without output, Radar can show logs from the previous run.',
        importance: 6,
      },
      {
        id: 'keda-pause-resume',
        icon: Scale,
        title: 'Pause and resume KEDA scaling',
        description: 'Review a pause or resume on a ScaledObject or ScaledJob. On a ScaledObject, you can also choose how many replicas to keep while paused.',
        importance: 6,
      },
      {
        id: 'inference-serving',
        icon: Activity,
        title: 'Diagnose model serving problems',
        description: 'Find KServe failures in Issues. With Prometheus scraping vLLM or SGLang, check queue depth, cache use and time to first token in workload Metrics.',
        importance: 5,
      },
      {
        id: 'pod-file-editing',
        icon: Braces,
        title: 'Edit text files in a running Pod',
        description: 'With exec access, edit a file in the preview. If the file changed since you opened it, Radar keeps your edits and stops the save.',
        importance: 4,
      },
    ],
    improvements: [
      'Choose a Pod debug profile and stop debug containers',
      'Shared installs require sign-in for Node debug and the General Pod debug profile',
      'Service port forwards try to reconnect when a Pod goes away',
      'StatefulSet scale-down previews warn about PVC deletion',
      'MCP apply and patch reject redaction markers',
      'Sveltos ClusterSummaries show failures and Helm conflicts',
      'Download a full Velero backup or restore log',
      'Request cert-manager renewals and External Secrets syncs',
    ],
  },
  {
    version: 'v1.24.0',
    highlights: [
      {
        id: 'home-capacity-and-health',
        icon: LayoutDashboard,
        title: 'A redesigned Home: capacity, workloads and issues at a glance',
        description: 'Home is redesigned: node-pool capacity and workload health on top, open issues beside the integrations, and problem counts that open each list.',
        leadDescription: 'Home has a new look, built around the cluster itself: node-pool CPU and memory and workload health come first, and a problem count opens the matching list. Open issues run down the left, integrations sit in sections on the right, and a card says all clear only when Radar could read enough to know.',
        importance: 8,
      },
      {
        id: 'gpus-workspace',
        icon: Cpu,
        title: 'See who holds your GPUs and how busy they are',
        description: 'A new workspace shows who holds GPUs and which Pods wait; Node and workload pages add DCGM GPU activity.',
        importance: 8,
      },
      // Cards fill the grid row by row: keep each row's pair a similar height.
      {
        id: 'lighter-on-large-clusters',
        icon: Zap,
        title: 'Lighter on large clusters',
        description: 'Cached Pods use 38% less heap and Events 41% less, and Home loads 78% less JavaScript at startup.',
        importance: 6,
      },
      {
        id: 'gitops-activity-and-promote',
        icon: GitBranch,
        title: 'See GitOps work in flight; promote Rollouts',
        description: 'Topology and the GitOps tree show running syncs, reconciles and rollouts. Promote a waiting Argo Rollout from its card.',
        importance: 6,
        path: '/gitops',
        cta: 'Open GitOps',
      },
      {
        id: 'scheduling-diagnosis',
        icon: Layers,
        title: 'Why Pods and Kueue Workloads wait',
        description: 'Capacity lists Workloads awaiting Kueue admission. Issues name Karpenter launch failures, unusable pinned NodePools and the blocking taint.',
        importance: 6,
        path: '/capacity',
        cta: 'Open Capacity',
      },
      {
        id: 'kubernetes-1-38',
        icon: CircleArrowUp,
        title: 'Ready for Kubernetes 1.38',
        description: "Upgrade impact checks 1.38's feature gates and init-container limits; StatefulSets show Recreate progress.",
        importance: 6,
        path: '/checks/upgrade',
        cta: 'Open Upgrade impact',
      },
      {
        id: 'hardware-fault-issues',
        icon: ShieldAlert,
        title: 'Issues for GPU and node hardware faults',
        description: 'Radar reads NVSentinel, the EKS and AKS node monitors, node-problem-detector and kubelet device health.',
        importance: 5,
        path: '/issues',
        cta: 'Open Issues',
      },
    ],
    improvements: [
      'Per-user constrained impersonation on Kubernetes 1.36+',
      'Review StatefulSet/DaemonSet rollbacks and Kueue stop/resume',
      'Node pages show what scheduled Pods request',
      'Local investigations recheck whether their issue cleared',
      'Namespace picks stay put across GitOps and Timeline links',
      'Run Radar in one cluster and read another',
      'Fewer retries of a failing kubeconfig sign-in plugin',
      'Live Traffic suggests Grafana Beyla and skips a DNS wait',
    ],
  },
  {
    version: 'v1.23.0',
    highlights: [
      {
        id: 'running-code',
        icon: GitCommitHorizontal,
        title: 'See which commit each workload runs',
        description: 'Workloads name the commit each image runs and how Radar knows. Applications compare commits across environments; Deploys mark code changes.',
        leadDescription: "A new Source section names the repository and commit each container runs when its image records them, says how Radar knows, and shows the revision Argo CD or Flux last deployed beside it. Applications compare running commits across environments, Deploys and Timeline mark code changes and, when Radar can tell, which client set the image, and MCP agents can read the same evidence. When an image doesn't record its commit, Radar says so and shows how to add it.",
        importance: 8,
        path: '/applications',
        cta: 'Open Applications',
      },
      {
        id: 'agent-runtime-workspaces',
        icon: Bot,
        title: 'Workspaces for kagent, Agent Sandbox and Agent Substrate',
        description: "See which kagent Agents can't start and why, which Sandboxes and claims are broken, and, with Substrate API access, where each actor runs.",
        importance: 7,
      },
      {
        id: 'vulnerability-pod-risk',
        icon: ShieldAlert,
        title: 'Prioritize CVEs by Pod risk',
        description: 'Filter Vulnerabilities by Pod risk, such as privileged or running as root, or by OS end of life, and see who owns affected workloads.',
        importance: 7,
        path: '/checks/vulnerabilities',
        cta: 'Open Vulnerabilities',
      },
      {
        id: 'issues-new-and-grouped',
        icon: Activity,
        title: 'New issues marked, repeat issues grouped',
        description: 'Issues marks what started since your last visit. A missing node label blocking many workloads, or a Job created on every run, is one issue.',
        importance: 6,
        path: '/issues',
        cta: 'Open Issues',
      },
      {
        id: 'calico-live-traffic',
        icon: Network,
        title: 'Calico in Live Traffic',
        description: 'With Calico 3.30+ and Goldmane running, Live Traffic shows bytes each way, the Service used, and the policy that denied a connection.',
        importance: 6,
        path: '/traffic',
        cta: 'Open Live Traffic',
      },
      {
        id: 'reviewed-actions-evict',
        icon: ScanSearch,
        title: 'Know what manages a workload before you change it, and evict Pods',
        description: 'Scale names the HPA or KEDA object in charge; restart, rollback and CronJob changes name Argo CD or Flux. Pods get Evict, through the eviction API.',
        importance: 6,
      },
      {
        id: 'custom-relationship-rules',
        icon: Link2,
        title: 'Link your own CRDs with relationship rules',
        description: 'Say which field of your CRD names another object, and Radar shows the link in Related Resources, Topology and MCP.',
        importance: 6,
      },
    ],
    improvements: [
      // The grid fills row by row: pair lines of similar length.
      'MCP: get_cluster_overview replaces get_dashboard and reads its problems from Issues',
      'Codex can apply a confirmed Diagnose fix, and AI answers no longer load remote images',
      'Topology routes edges around cards with readable labels, and shows ReplicaSets that nothing owns',
      'Radar says when the API server stops answering, and ends logs and terminals whose connection closed',
      'NetworkPolicy drawers show one card per rule; Reachability names the policy that refused its probe Pod',
      'Fewer false alarms for CoreDNS rewrite and template rules and for Pod volumes no container mounts',
      'Copy a link to any resource or open issue from its header',
      'Caretta Live Traffic shows bytes for the selected time range',
    ],
  },
  {
    version: 'v1.22.0',
    highlights: [
      {
        id: 'app-deploys-timeline',
        icon: History,
        title: 'Detailed deployment and rollout history for applications and workloads',
        description: 'Applications get a Deploys tab (Helm, Flux and Argo CD, with Argo sync diffs) and a richer Timeline; workloads get a Revisions tab to diff specs.',
        leadDescription: "The Timeline tab in Applications now puts deploys, config changes and problems in one view. A new Deploys tab tracks Helm releases, Flux history and Argo CD syncs (with inline rendered diffs when the Argo CD API is connected), and a new Revisions tab on workloads lets you diff pod templates even when the image tag didn't change.",
        importance: 7,
        path: '/applications',
        cta: 'Open Applications',
      },
      {
        id: 'new-integration-views',
        icon: Boxes,
        title: 'New integrations: MetalLB, Longhorn and k3s',
        description: 'MetalLB pools, peers and config Issues; Longhorn Volumes with live replicas, PV links and Issues; and k3s/RKE2 HelmChart badges and drawers.',
        importance: 7,
      },
      {
        id: 'issues-recent-changes',
        icon: GitCompareArrows,
        title: 'See what changed before an issue started',
        description: 'Issue rows and expanded details show recent changes before failure, and related issues group into one panel per application.',
        importance: 7,
        path: '/issues',
        cta: 'Open Issues',
      },
      {
        id: 'vulnerabilities-exposure-csv',
        icon: ShieldAlert,
        title: 'Prioritize exposed CVEs and export CSV',
        description: 'Sort CVEs by severity then external exposure, filter exposed workloads in UI or MCP, export full CSVs, and scan private Amazon ECR for Java4Shell.',
        importance: 7,
        path: '/checks/vulnerabilities',
        cta: 'Open Vulnerabilities',
      },
      {
        id: 'export-graphs',
        icon: Download,
        title: 'Export graphs to SVG and draw.io',
        description: 'Export Topology and Live Traffic as editable draw.io diagrams with K8s icons and namespace containers, vector SVG, or theme-matched images.',
        importance: 6,
        path: '/topology',
        cta: 'Open Topology',
      },
      {
        id: 'better-pod-log-secret-debugging',
        icon: Bug,
        title: 'Better Pod, log and Secret debugging',
        description: 'Start and reopen custom-image debug containers right from Pod details, stream ReplicaSet logs, copy Secret values unrevealed, and read any cert key.',
        importance: 6,
      },
      {
        id: 'more-metrics-sources',
        icon: ChartLine,
        title: 'OpenObserve, GKE and shared metrics stores',
        description: 'Connect local Radar to shared OpenObserve, chart GKE system metrics via Managed Prometheus, and keep shared multi-cluster stores scoped cleanly.',
        importance: 6,
      },
    ],
    improvements: [
      // The grid fills row by row: pair lines of similar length.
      'Match kubectl short names in the kind filter and Cmd-K, and see other-namespace counts on empty lists',
      'GitOps actions check missing permissions upfront and explain RBAC or admission refusals',
      'Flux flags sources ahead of what is applied, builds Activity from history, and follows ArtifactGenerators and dependsOn',
      'Traefik IngressRoute drawers show each rule path to ready backends, cert expiry and Middleware usage',
      'Stop or terminate Argo Workflows and submit WorkflowTemplates right from Radar',
      'Remote MCP clients can sign in with OAuth on standalone OIDC installs (--mcp-oauth / mcp.oauth.enabled)',
      'Beyla Live Traffic infers ports from Services and lets you hide node-to-node overlay UDP',
      'CloudNativePG Clusters gain a fleet backup/HA posture bar with one-click filters',
    ],
  },
  {
    version: 'v1.21.0',
    highlights: [
      {
        id: 'velero-workspace',
        icon: HardDrive,
        title: 'Manage your Velero backups in Radar',
        description: 'Run backups on demand, manage schedules, and inspect backup and restore contents, logs and per-volume progress.',
        leadDescription: 'Start a backup on demand, pause or resume schedules, and delete backups through Velero. Spot late schedules and storage problems, then open a backup or restore for its contents, logs and per-volume progress when available.',
        importance: 9,
        path: '/velero',
        cta: 'Open Backup & restore',
      },
      {
        id: 'relationship-performance',
        icon: Zap,
        title: 'Radar now uses up to 69% less CPU and 20% less peak heap memory',
        description: 'Resource neighborhoods respond faster. Applications show Services, routes and scalers even on large clusters.',
        importance: 8,
      },
      {
        id: 'running-image-vulnerabilities',
        icon: ShieldAlert,
        title: 'New Vulnerabilities view',
        description: 'See CVEs for running images in one place with Trivy Operator. Find affected workloads, available fixes and gaps in scan coverage.',
        importance: 8,
        path: '/checks/vulnerabilities',
        cta: 'Open Vulnerabilities',
      },
      {
        id: 'agent-runtime-health',
        icon: Bot,
        title: 'Agent Sandbox and Agent Substrate',
        description: 'See Sandbox and WorkerPool status and issues. With Prometheus, check WorkerPool capacity and snapshot health on Nodes.',
        importance: 7,
      },
      {
        id: 'java4shell-check',
        icon: ScanSearch,
        title: 'Check for Java4Shell',
        description: 'Find affected Java versions in Checks or with radar check java4shell. Node CPU features help prioritize fixes. Works without Trivy.',
        importance: 7,
        path: '/checks/vulnerabilities',
        cta: 'Open Java4Shell check',
      },
      {
        id: 'flux-operator',
        icon: GitBranch,
        title: 'Flux Operator in GitOps',
        description: 'See Flux versions, controller readiness and failing reconciler counts in GitOps. Open dedicated views for Flux Operator resources.',
        importance: 7,
        path: '/gitops',
        cta: 'Open GitOps',
      },
    ],
    improvements: [
      'Pod Logs opens on the init container holding up startup, and the Pods table distinguishes starting containers from failures',
      'Radar retries namespace and permission checks after timeouts when switching clusters',
      'GitOps refreshes live for Argo CD and Flux, with clearer rollout, auto-sync and managed resource details',
      'Istio Live Traffic shows waypoint requests and errors, rates for the selected time range, and TCP throughput',
      'Pages load faster, long timelines scroll smoothly, and resource views fetch only the check badges they display',
      'Windows Desktop gains a compact title bar, single-instance launch, safer updates, better PowerShell defaults and fixed zoom shortcuts',
      'New views for system-upgrade-controller Plans, CSI snapshots and Strimzi Kafka, plus CloudNativePG backup checks',
      'Denser resource tables fit columns to their contents and hide lower-priority columns when space is tight',
    ],
  },
  {
    version: 'v1.20.0',
    highlights: [
      {
        id: 'crd-schema-browser',
        icon: Braces,
        title: 'Explore CRDs and their schemas',
        description: 'CRDs now have a sidebar row and a schema browser. Search fields, paste a path from an API error, and read types, defaults and validation rules.',
        leadDescription: "CustomResourceDefinitions now have a sidebar row, and typing crd finds them in Cmd-K. The drawer and a full Schema tab show each version's fields in a tree like kubectl explain, with types, defaults and validation rules. Paste a path from an API server error to find the field and see the rules on its parents.",
        importance: 8,
        path: '/resources/customresourcedefinitions?apiGroup=apiextensions.k8s.io',
        cta: 'Open CRDs',
      },
      {
        id: 'rollbacks-safer-syncs',
        icon: Undo2,
        title: 'Reliable rollbacks and safer Argo CD syncs',
        description: "Argo CD rollback works and reports what it deployed; Deployment rollback matches kubectl. Syncs keep the Application's options and leave pruning off.",
        importance: 7,
        path: '/gitops',
        cta: 'Open GitOps',
      },
      {
        id: 'kueue-support',
        icon: Layers,
        title: 'Deep Kueue support',
        description: 'Browse queue Workloads, admission history and Kueue-reported pending positions. Issues flag rejected checks and broken queues, not quota waits.',
        importance: 7,
      },
      {
        id: 'issues-more-failures',
        icon: ShieldAlert,
        title: 'Issues explain more failures',
        description: 'Failed cert-manager renewals, evicted Pods with their node, surge deadlocks on ReadWriteOnce volumes, and webhooks that may block Pod creation.',
        importance: 6,
        path: '/issues',
        cta: 'Open Issues',
      },
      {
        id: 'deeper-operator-support',
        icon: Boxes,
        title: 'Deeper Strimzi, Ray, JobSet and KServe support',
        description: 'See failed connector tasks even when Ready, JobSet members in Topology and current Ray Pod logs. KServe flags failed components, not planned stops.',
        importance: 6,
      },
      {
        id: 'application-evidence',
        icon: Database,
        title: 'Collect RabbitMQ, NATS and Vault evidence locally',
        description: "On local Radar, collect one Pod's RabbitMQ alarms, NATS consumer counters or Vault seal state from a default plaintext endpoint.",
        importance: 6,
      },
      {
        id: 'otel-flagger',
        icon: Activity,
        title: 'Deeper OpenTelemetry and Flagger support',
        description: 'Flagger Issues name missing targets, metric templates and provider Secrets. AI diagnosis reads Collectors and Canaries through current workloads.',
        importance: 5,
      },
    ],
    improvements: [
      // The grid fills row by row: pair lines of similar length.
      'Switching to an unreachable context keeps your current cluster; Cannot Connect says since when',
      'Issue rows and Investigate buttons show recent local investigations; see an example before your first',
      'Limit what Radar can reach with rbac.namespaces, disableExec and --disable-auto-port-forward',
      'GitOps trees show operator-created workloads; drawers link webhooks, issuers and Secrets',
      'get_changes includes RBAC and Node edits; search finds resources by a pasted IP or ip:port',
      'Issues link a missing Secret to its SealedSecret',
    ],
  },
  {
    version: 'v1.19.0',
    highlights: [
      {
        id: 'investigate-a-question',
        icon: MessageCircleQuestionMark,
        title: 'Start an AI investigation from a question',
        description: 'Describe what you see, like "checkout is slow", with or without a resource, and choose where to start and how far back to look.',
        leadDescription: "When Radar runs locally, investigations no longer need a resource to start. On the Investigations page, describe what you are seeing, choose the namespaces to start in and how far back to look, and optionally pin a resource by typing @. Or type a symptom into the Omnibar to open the composer with your words. Findings now lead with the verdict and show more of the metrics charts the agent cited inline, and Radar's routine read limits no longer crowd out the open questions.",
        importance: 9,
      },
      {
        id: 'mcp-delete-exec-tools',
        icon: Bot,
        title: 'New MCP tools: delete and exec',
        description: "delete_resource previews a deletion's likely impact and requires confirmation before deleting. Opt-in exec_pod runs one command in a container.",
        importance: 7,
      },
      {
        id: 'read-coverage',
        icon: ScanSearch,
        title: "Answers say what Radar couldn't see",
        description: "Resource tables, search and MCP tools say when an answer is partial and why, so neither you nor an agent reads a gap as absence.",
        importance: 6,
      },
      {
        id: 'issues-new-checks',
        icon: ShieldAlert,
        title: 'New issue checks',
        description: 'Issues now flag expired TLS certificates in use, dropped Traefik routes, Pods stuck on readiness gates, blocked Argo CD auto-sync and failed canaries.',
        importance: 6,
        path: '/issues',
        cta: 'Open Issues',
      },
      {
        id: 'issues-fewer-false-alarms',
        icon: BellOff,
        title: 'Fewer false alarms',
        description: 'Issues stop flagging completed Pods, in-budget Deployment rollout dips, expected pause and deletion conditions, and recovered Cluster API Machines.',
        importance: 6,
      },
      {
        id: 'custom-resource-changes',
        icon: GitCompareArrows,
        title: 'Custom-resource history names changed fields',
        description: 'Change history names the custom-resource fields that changed, with values when safe to show. get_changes for a kind also returns creates and deletes.',
        importance: 5,
      },
    ],
    improvements: [
      'The Delete dialog previews owned objects, GitOps cleanup and storage at risk',
      'Phone layouts for Home, Issues, Resources, Topology, Helm and Capacity',
      'Native views for OpenTelemetry Operator collectors and Flagger canaries',
      'Related Resources and Managed By tell owners apart from GitOps managers',
      'Investigations check Claude Code and Codex sign-in, and let you stop a run when all slots are busy',
      'The install script verifies checksums; Helm installs check repository checksums when published',
      'Windows desktop updates work again; --no-version-check turns off automatic checks',
    ],
  },
  {
    version: 'v1.18.0',
    highlights: [
      {
        id: 'trivy-cve-search',
        icon: Search,
        title: 'Investigate CVEs across your cluster',
        description: 'Search Trivy findings by CVE, package or image, including in resource tables. MCP agents can inventory declared runtime versions.',
        leadDescription: 'With Trivy Operator installed, search globally or within report tables by CVE, package, failed check ID or image to find matching scan reports, then open a report for installed and fixed package versions. Partial searches say what could not be checked. MCP agents can also inventory runtime versions declared by running images and compare supported versions with a fixed release. Missing or unreadable declarations stay unknown; image metadata does not verify a fix.',
        importance: 8,
      },
      {
        id: 'mcp-guidance-waits-controls',
        icon: Bot,
        title: 'More capable agents through MCP',
        description: 'MCP agents get built-in tool guidance and can wait for rollouts, readiness or deletion. An optional read-only mode exposes only read tools.',
        importance: 5,
      },
      {
        id: 'investigation-change-evidence',
        icon: GitCompareArrows,
        title: 'See more of what changed',
        description: 'Investigations show more spec edits, NetworkPolicy changes, Secret rotations and stale env readers, and flag incomplete history.',
        importance: 5,
      },
      {
        id: 'workload-blockers',
        icon: Network,
        title: 'Better issue detection and warnings',
        description: 'Issues catch more network, storage and scheduling problems, add diagnostic context, and flag checks that could not complete.',
        importance: 5,
        path: '/issues',
        cta: 'Open Issues',
      },
      {
        id: 'log-viewer-improvements',
        icon: ScrollText,
        title: 'Log viewer improvements',
        description: 'Keep your place in fast-moving logs, select text without auto-scroll, and wait for containers to start with clearer status messages.',
        importance: 4,
      },
    ],
    improvements: [
      'Resource tables remember your column order for each kind',
      'Open terminals and browse files in native sidecars',
      'Node drains keep results visible and name remaining Pods',
      'Audits recognize shared Pod CPU and memory budgets',
      'Helm upgrades need a confirmed source; find public sources on ArtifactHub',
      'Prometheus reconnects automatically when it appears',
      'Argo CD views confirm when a local resource is missing',
    ],
  },
  {
    version: 'v1.17.0',
    highlights: [
      {
        id: 'cloudnative-pg',
        icon: Database,
        title: 'CloudNativePG, end to end',
        description: 'See which Postgres cluster needs attention and why, whether its backups would restore, and switch over, fence or restore with a review first.',
        leadDescription: 'New views for CloudNativePG show which Postgres cluster needs attention and why, what each instance is doing, and whether its backups would actually let you restore. Create, restore, back up, switch over, fence and hibernate from Radar: you review exactly what will be written, then Radar follows the operation until it sees the outcome.',
        importance: 9,
        path: '/cnpg',
        cta: 'Open CloudNativePG',
      },
      {
        id: 'live-traffic-large-clusters',
        icon: Network,
        title: 'Live Traffic on large Cilium clusters',
        description: 'Traffic is drawn per workload and stays fast on big clusters. Focus on one workload, or get a connection list when the map is too big.',
        importance: 7,
        path: '/traffic',
        cta: 'Open Live Traffic',
      },
      {
        id: 'gitops-revert-warnings',
        icon: Undo2,
        title: 'Know before an edit gets reverted',
        description: 'Before Radar edits an object owned by Argo CD, Flux or Helm, it tells you whether the owner will undo the change.',
        importance: 6,
      },
      {
        id: 'stuck-deletion-issues',
        icon: Hourglass,
        title: 'Issues for stuck deletions',
        description: "Helm uninstalls and custom resources stuck deleting raise issues, and so do volumes that can't attach to their node's machine type.",
        importance: 6,
        path: '/issues',
        cta: 'Open Issues',
      },
      {
        id: 'audit-unused-storage',
        icon: HardDrive,
        title: 'Cluster Audit finds unused storage',
        description: 'Claims nothing uses, claims Pending for over a day, and Released PersistentVolumes, with their size and storage class.',
        // Below v1.16's headline at its 0.75 weight, so an upgrade from v1.15
        // still shows that card.
        importance: 4,
        path: '/checks',
        cta: 'Open Checks',
      },
    ],
    improvements: [
      // The grid fills row by row: pair lines of similar length.
      "Capacity explains why a node pool isn't scaling down",
      'Nodes being removed show as removed, not failed',
      'Helm actions on Flux releases change the right objects',
      'Flux Sync with source matches flux reconcile --with-source',
      'Topology links Services only to the Pods they select',
      'Namespaces stuck Terminating show what holds them',
      'Filters stay put when you switch kinds or sections',
      'Skip an audit check per resource with an annotation',
    ],
  },
  {
    version: 'v1.16.0',
    highlights: [
      {
        id: 'restart-loop-issues',
        icon: RefreshCcw,
        title: 'One steady issue per crash loop',
        description: 'A crash-looping container stays one issue until it recovers, with probe failures and exits as evidence. No more repeat alerts.',
        leadDescription: 'A restarting container is one issue until it recovers, instead of a new one on every check, so no more repeat alerts and investigations. Probe failures, the last exit and how many replicas are affected sit on it as evidence, and severity follows impact.',
        importance: 6,
        path: '/issues',
        cta: 'Open Issues',
      },
      {
        id: 'log-viewer',
        icon: ScrollText,
        title: 'Log viewer enhancements',
        description: 'Levels from the logger itself, stack traces kept with their errors, Hide matching, and a chip for lines without a level.',
        importance: 5,
      },
      {
        id: 'per-cluster-settings',
        icon: SlidersHorizontal,
        title: 'Separate settings for each cluster',
        description: 'Running Radar locally, each kubeconfig context keeps its own Metrics, Argo CD and Cost connections.',
        importance: 4,
      },
    ],
    improvements: [
      // The grid fills row by row: pair lines of similar length.
      "A workload's Timeline shows only its own history",
      "Timeline's Problems filter no longer hides crash loops",
      'Live Traffic figures corrected for Cilium and Istio',
      'Saved namespace picks survive a failing namespace list',
      'Terminal tabs show and keep the context they opened for',
      'YAML review flags a resource that changed after review',
      'Helm chart meets the Pod Security restricted profile',
      'Helm chart extraArgs passes through any Radar flag',
    ],
  },
  {
    version: 'v1.15.0',
    highlights: [
      {
        id: 'ai-investigations',
        icon: Bot,
        title: 'AI investigations that show their work',
        // No link: the investigations page redirects home when this run
        // mode can't host local agents.
        description: 'A clear verdict and the story of what broke, with the evidence placed where the agent cites it. Runs on OpenCode too.',
        leadDescription: 'A clear verdict and the story of what broke, with the charts, logs and config behind it placed where the agent cites them. Runs on OpenCode too, including AWS Bedrock.',
        importance: 9,
      },
      {
        id: 'gitops-manifest-diff',
        icon: GitCompareArrows,
        title: 'Full manifest diffs for Argo CD resources',
        description: 'Compare the Git-rendered and live manifest of a drifted Argo CD resource, side by side or unified.',
        importance: 8,
        path: '/gitops',
        cta: 'Open GitOps',
      },
      {
        id: 'rightsizing-risks-first',
        icon: Scale,
        title: 'Rightsizing and cost data in MCP',
        description: 'Agents get new optimized tools. Risks (OOM, limit conflicts and throttling) lead before cost-saving, in the UI as well.',
        importance: 7,
        path: '/cost/rightsizing',
        cta: 'Open Rightsizing',
      },
      {
        id: 'batch-ai-workloads',
        icon: Layers,
        title: 'Deeper batch + AI/ML workloads support',
        description: 'Dedicated pages for Kueue, JobSet and Ray resources, and Job and JobSet details now show why a queued job has no Pods.',
        importance: 7,
      },
      {
        id: 'rollout-traffic-topology',
        icon: Network,
        title: 'Canary and blue-green in Topology',
        description: 'See canary and stable Pods, which Services route to each side, and the canary traffic weight.',
        importance: 7,
        path: '/topology',
        cta: 'Open Topology',
      },
    ],
    improvements: [
      // The grid fills row by row: pair lines of similar length.
      'Resource tables remember your sort for each kind',
      'Install Helm charts from OCI registries',
      'Checks flag expired and expiring TLS certificates',
      'Radar Desktop keeps your preferences across restarts',
      'Issues show where a failing Pod differs from its template',
      'PVC details say why usage data is unavailable',
      'Issues catch Strimzi connector and admission webhook failures',
      'Bind the web UI to a specific IP with --listen-address',
    ],
  },
]

export function releaseNotesFor(
  version: string | undefined,
  catalog: ReleaseNotes[] = RELEASE_NOTES,
): ReleaseNotes | undefined {
  if (!version) return undefined
  const normalized = version.startsWith('v') ? version : `v${version}`
  return catalog.find(notes => notes.version === normalized || releaseLine(notes.version) === normalized)
}

/** The release line a catalog entry covers, e.g. v1.15 for v1.15.0: its patches show the same notes. */
export function releaseLine(version: string): string {
  return version.replace(/^(v\d+\.\d+)\.\d+$/, '$1')
}

/** The entries at or below `version`, newest first: what that version's user has access to. */
function releasesUpTo(version: string, catalog: ReleaseNotes[]): ReleaseNotes[] {
  return catalog
    .filter(notes => (compareVersions(notes.version, version) ?? 1) <= 0)
    .sort((a, b) => compareVersions(b.version, a.version) ?? 0)
}

/** The newest notes for a release at or below `version`. */
export function latestReleaseNotesFor(
  version: string | undefined,
  catalog: ReleaseNotes[] = RELEASE_NOTES,
): ReleaseNotes | undefined {
  if (!version) return undefined
  return releasesUpTo(version, catalog)[0]
}

/**
 * The entries a user hasn't seen, newest first: those after `lastSeen`, up to
 * the running version. A fresh install has nothing to compare against and gets
 * none; an install that predates the seen record, or whose record isn't a
 * version, gets them all.
 */
export function unreadReleases(
  currentVersion: string,
  lastSeen: string | null,
  priorInstall: boolean,
  catalog: ReleaseNotes[] = RELEASE_NOTES,
): ReleaseNotes[] {
  const available = releasesUpTo(currentVersion, catalog)
  if (lastSeen === null) return priorInstall ? available : []
  return available.filter(notes => (compareVersions(notes.version, lastSeen) ?? 1) > 0)
}

// How much a highlight counts by how far back its release is. A user who
// skipped releases sees the best of them, weighted toward the newest; older
// releases than this list covers are left to the changelog.
export const RELEASE_WEIGHTS = [1, 0.75, 0.5]
export const MAX_CARDS = 7
const MAX_CARDS_WITH_IMAGE = 5
// Auto-open weighs only the strongest cards, so a release can't clear the bar
// on a long list of minor ones.
export const SCORED_CARDS = 5
export const MAX_LINES = 8
// A fuller set of useful improvements can merit an announcement even without
// a single release-defining feature.
export const AUTO_OPEN_SCORE = 25

export interface ComposedHighlight extends ReleaseHighlight {
  version: string
  score: number
}

export interface ComposedLine {
  version: string
  text: string
}

export interface ComposedNotes {
  /** The releases shown, newest first. */
  versions: string[]
  /** The first one leads the dialog at full width. */
  highlights: ComposedHighlight[]
  lines: ComposedLine[]
  /** Sum of the strongest shown highlights' scores, up to SCORED_CARDS. */
  score: number
  /** False when older unseen releases were left out. */
  complete: boolean
}

/** One dialog from releases ordered newest first. */
export function composeReleaseNotes(releases: ReleaseNotes[]): ComposedNotes {
  const shown = releases.slice(0, RELEASE_WEIGHTS.length)
  // Built newest release first, in authored order, so the stable sort breaks
  // ties the same way.
  const ranked = shown
    .flatMap((notes, i) => notes.highlights.map(h => ({ ...h, version: notes.version, score: h.importance * RELEASE_WEIGHTS[i] })))
    .sort((a, b) => b.score - a.score)
  const cardLimit = ranked[0]?.leadImage ? MAX_CARDS_WITH_IMAGE : MAX_CARDS
  const highlights = ranked.slice(0, cardLimit)
  const lines: ComposedLine[] = [
    ...ranked.slice(cardLimit).map(h => ({ version: h.version, text: h.title })),
    ...shown.flatMap(notes => notes.improvements.map(text => ({ version: notes.version, text }))),
  ].slice(0, MAX_LINES)
  return {
    versions: shown.map(notes => notes.version),
    highlights,
    lines,
    score: highlights.slice(0, SCORED_CARDS).reduce((sum, h) => sum + h.score, 0),
    complete: shown.length === releases.length,
  }
}
