import {
  SveltosClusterRenderer,
  SveltosClusterSummaryRenderer,
  SveltosProfileRenderer,
  SveltosClusterConfigurationRenderer,
  SveltosClusterReportRenderer,
  SveltosClusterSetRenderer,
  SveltosClassifierRenderer,
  getSveltosClusterSetStatus,
} from '../resources/renderers'
import {
  isSveltosProfileKind,
  SVELTOS_CLUSTER_GROUP,
  SVELTOS_CONFIG_GROUP,
  SVELTOS_STATE_LABEL,
  SVELTOS_STATE_TONE,
  sveltosClusterConnectionStatus,
} from '../gitops/sveltos-display'
import type { SveltosResourceFacts } from '../../types/sveltos'
import { getCRDStatus } from '../resources/resource-utils-crd'
import { FLUX_OPERATOR_GROUP, FLUX_OPERATOR_PLURALS, getFluxOperatorStatus } from '../resources/resource-utils-flux-operator'
import { getStrimziConnectorStatus, getStrimziClusterStatus, isStrimziKafka, isStrimziKafkaNodePool } from '../resources/resource-utils-strimzi'
import { StrimziConnectorRenderer } from '../resources/renderers/StrimziConnectorRenderer'
import { StrimziKafkaRenderer, StrimziKafkaNodePoolRenderer } from '../resources/renderers/StrimziKafkaRenderer'
import { getVolumeSnapshotStatus, isVolumeSnapshot, isVolumeSnapshotContent, isVolumeSnapshotClass } from '../resources/resource-utils-volumesnapshot'
import { VolumeSnapshotRenderer, VolumeSnapshotContentRenderer, VolumeSnapshotClassRenderer } from '../resources/renderers/VolumeSnapshotRenderers'
import { getVolumeAttachmentStatus, isVolumeAttachment } from '../resources/resource-utils-volumeattachment'
import { VolumeAttachmentRenderer } from '../resources/renderers/VolumeAttachmentRenderer'
import { getMetalLBPoolStatus, getMetalLBConfigurationStateStatus, isMetalLBIPAddressPool, isMetalLBL2Advertisement, isMetalLBBGPAdvertisement, isMetalLBBGPPeer, isMetalLBConfigurationState } from '../resources/resource-utils-metallb'
import { MetalLBIPAddressPoolRenderer, MetalLBL2AdvertisementRenderer, MetalLBBGPAdvertisementRenderer, MetalLBBGPPeerRenderer, MetalLBConfigurationStateRenderer } from '../resources/renderers/MetalLBRenderers'
import { KagentAgentRenderer } from '../resources/renderers/KagentAgentRenderer'
import { getKagentStatus, isKagentAgent } from '../resources/resource-utils-kagent'
import { getOpenTelemetryCollectorStatus, getOpenTelemetryInstrumentationStatus } from '../resources/resource-utils-opentelemetry'
import { OpenTelemetryCollectorRenderer, OpenTelemetryInstrumentationRenderer } from '../resources/renderers/OpenTelemetryRenderers'
import { FlaggerCanaryRenderer, FlaggerMetricTemplateRenderer } from '../resources/renderers/FlaggerRenderers'
import { K3sHelmChartConfigRenderer, K3sHelmChartRenderer } from '../resources/renderers/K3sHelmRenderers'
import { K3S_HELM_GROUP, getK3sHelmChartStatus } from '../resources/resource-utils-k3s'
import { UpgradePlanRenderer } from '../resources/renderers/UpgradePlanRenderer'
import { UPGRADE_PLAN_GROUP, getUpgradePlanStatus } from '../resources/resource-utils-upgrade-plan'
import { SecretProviderClassRenderer, type SecretProviderClassRendererProps } from '../resources/renderers/SecretsStoreRenderers'
import { SECRETS_STORE_GROUP } from '../resources/resource-utils-secrets-store'
import { getFlaggerCanaryStatus } from '../resources/resource-utils-flagger'
import { getGitOpsTool } from '../gitops/detail-helpers'
import { apiVersionToGroup } from '../../utils/navigation'
import { hasReflectorDetails } from '../resources/renderers/ReflectorSection'
import { clsx } from 'clsx'
import { SEVERITY_BADGE, HEALTH_BADGE_COLORS } from '../../utils/badge-colors'
import { isArgoRolloutResource } from '../../utils/workload-rollout'
import { getGenericResourceStatus } from '../resources/generic-status'
import {
  getPodStatus,
  getWorkloadDisplayStatus,
  getWorkloadStatus,
  getJobStatus,
  getCronJobStatus,
  getHPAStatus,
  getServiceStatus,
  getNodeStatus,
  getPVCStatus,
  getAnalysisRunStatus,
  getWorkflowStatus,
  getCronWorkflowStatus,
  getCertificateStatus,
  getPVStatus,
  getClusterIssuerStatus,
  getIssuerStatus,
  getOrderState,
  getChallengeState,
  getCertificateRequestStatus,
  getGatewayStatus,
  getGatewayClassStatus,
  getRouteStatus,
  getSealedSecretStatus,
  getPDBStatus,
  getGitRepositoryStatus,
  getExternalArtifactStatus,
  getArtifactGeneratorStatus,
  getOCIRepositoryStatus,
  getHelmRepositoryStatus,
  getKustomizationStatus,
  getFluxHelmReleaseStatus,
  getFluxAlertStatus,
  getArgoApplicationStatus,
  getVulnerabilityReportStatus,
  getConfigAuditReportStatus,
  getExposedSecretReportStatus,
  getRbacAssessmentReportStatus,
  getClusterComplianceReportStatus,
  getSbomReportStatus,
} from '../resources/resource-utils'
import {
  LabelsSection,
  AnnotationsSection,
  MetadataSection,
  EventsSection,
  RelatedResourcesSection,
  ExternalLinksSection,
  AppInfoSection,
} from '../ui/drawer-components'
import { getNodePoolStatus, getNodeClaimStatus, getEC2NodeClassStatus } from '../resources/resource-utils-karpenter'
import { getScaledObjectStatus, getScaledJobStatus } from '../resources/resource-utils-keda'
import { getServiceMonitorStatus, getPrometheusRuleStatus, getPodMonitorStatus } from '../resources/resource-utils-prometheus'
import { getPolicyReportStatus, getKyvernoPolicyStatus } from '../resources/resource-utils-kyverno'
import { getKyvernoRequestState, getKyvernoReportStatus } from '../resources/resource-utils-kyverno-queue'
import {
  KYVERNO_MODERN_PLURALS,
  getModernKyvernoPolicyStatus,
  isModernKyvernoPolicy,
} from '../resources/resource-utils-kyverno-modern'
import {
  getKyvernoCleanupPolicyStatus,
  getKyvernoPolicyExceptionStatus,
  isAnyKyvernoPolicyException,
} from '../resources/resource-utils-kyverno-exceptions'
import { getResourceClaimStatus, getResourceClaimTemplateStatus, getDeviceClassStatus, getResourceSliceStatus } from '../resources/resource-utils-dra'
import { getNvidiaClusterPolicyStatus, getNvidiaDriverStatus } from '../resources/resource-utils-nvidia'
import { isKueueQueueResource, getClusterQueueStatus, getLocalQueueStatus, getKueueWorkloadStatus, getResourceFlavorStatus, getAdmissionCheckStatus, getProvisioningRequestStatus } from '../resources/resource-utils-kueue'
import { getRayClusterStatus, getRayJobStatus, getRayServiceStatus, getRayCronJobStatus } from '../resources/resource-utils-ray'
import { getLeaderWorkerSetStatus, getJobSetStatus, isJobSetV1Alpha2 } from '../resources/resource-utils-jobset-lws'
import { getInferenceServiceStatus, getServingRuntimeStatus, getInferenceGraphStatus, getTrainedModelStatus, getLLMInferenceServiceStatus } from '../resources/resource-utils-kserve'
import { getInferencePoolStatus, getInferenceObjectiveStatus } from '../resources/resource-utils-inference-gateway'
import { getVolcanoJobStatus, getVolcanoQueueStatus, getVolcanoPodGroupStatus, getJobFlowStatus, getJobTemplateStatus } from '../resources/resource-utils-volcano'
import { getKaiQueueStatus, getKaiPodGroupStatus } from '../resources/resource-utils-kai'
import { getKaitoWorkspaceStatus, getRAGEngineStatus } from '../resources/resource-utils-kaito'
import { getSandboxClaimStatus, getSandboxStatus, getSandboxWarmPoolStatus, getWorkerPoolStatus, isAgentSandboxExtensionResource, isAgentSandboxResource, isSubstrateResource } from '../resources/resource-utils-agent-runtimes'
import { getNIMServiceStatus, getNIMCacheStatus, getNIMPipelineStatus } from '../resources/resource-utils-nim'
import { getBackendTLSPolicyStatus, getListenerSetStatus, isBackendTLSPolicyV1Alpha2 } from '../resources/resource-utils-gateway'
import { getAgentgatewayBackendStatus, getAgentgatewayPolicyStatus, isAgentgatewayResource } from '../resources/resource-utils-agentgateway'
import {
  getDynamoComponentDeploymentStatus,
  getDynamoGraphDeploymentStatus,
  getKubeAIModelStatus,
  isDynamoComponentDeployment,
  isDynamoGraphDeployment,
  isKubeAIModel,
} from '../resources/resource-utils-dynamo-kubeai'
import { getAMDDeviceConfigStatus } from '../resources/resource-utils-amd-gpu'
import { getPyTorchJobStatus, getTFJobStatus, getMPIJobStatus, getTrainJobStatus } from '../resources/resource-utils-kubeflow-training'
import { getBackupStatus, getRestoreStatus, getScheduleStatus, getBSLStatus, getBackupRepositoryStatus, isVeleroResource } from '../resources/resource-utils-velero'
import {
  getVirtualServiceStatus,
  getDestinationRuleStatus,
  getIstioGatewayStatus,
  getServiceEntryStatus,
  getPeerAuthenticationStatus,
  getAuthorizationPolicyStatus,
} from '../resources/resource-utils-istio'
import { LonghornVolumeRenderer } from '../resources/renderers/LonghornVolumeRenderer'
import { getLonghornVolumeStatus, LONGHORN_GROUP } from '../resources/resource-utils-longhorn'
import { isCoreNode } from '../resources/resource-utils'
import { getCNPGClusterStatus, getCNPGBackupStatus, getCNPGScheduledBackupStatus, getCNPGPoolerStatus, getCNPGObjectStoreStatus, getCNPGDeclarativeStatus, isApiGroup, CNPG_GROUP } from '../resources/resource-utils-cnpg'
import { getExternalSecretStatus, getPushSecretStatus, getClusterExternalSecretStatus, getSecretStoreStatus, getClusterSecretStoreStatus } from '../resources/resource-utils-eso'
import {
  getKnativeConditionStatus,
  getRevisionStatus,
} from '../resources/resource-utils-knative'
import { getHTTPProxyStatus } from '../resources/resource-utils-contour'
import { getCertificateSigningRequestStatus, isCertificateSigningRequest } from '../resources/resource-utils-csr'
import {
  isCalicoApiVersion,
  isCalicoPolicyKind,
  isCalicoStagedKubernetesNetworkPolicyKind,
  isCoreNetworkPolicyKind,
} from '../resources/resource-utils-calico'
import { getClusterStatus as getCAPIClusterStatus, getMachineStatus, getMachineDeploymentStatus, getMachineSetStatus, getMachinePoolStatus, getKCPStatus, getClusterClassStatus, getMachineHealthCheckStatus } from '../resources/resource-utils-capi'
import { getAWSMCPStatus, getAWSMMPStatus, getAWSMachineStatus, getAWSManagedClusterStatus } from '../resources/resource-utils-aws-capi'
import { getGCPMCPStatus, getGCPMMPStatus, getGCPMachineStatus, getGCPManagedClusterStatus } from '../resources/resource-utils-gcp-capi'
import { getAzureMCPStatus, getAzureMMPStatus, getAzureMachineStatus, getAzureManagedClusterStatus } from '../resources/resource-utils-azure-capi'
import {
  PodRenderer,
  WorkloadRenderer,
  ReplicaSetRenderer,
  ServiceRenderer,
  IngressRenderer,
  ConfigMapRenderer,
  SecretRenderer,
  JobRenderer,
  JobSetRenderer,
  KueueWorkloadRenderer,
  RayServiceRenderer,
  InferenceServiceRenderer,
  LLMInferenceServiceRenderer,
  InferencePoolRenderer,
  InferenceObjectiveRenderer,
  LeaderWorkerSetRenderer,
  AgentgatewayBackendRenderer,
  AgentgatewayPolicyRenderer,
  DynamoGraphDeploymentRenderer,
  DynamoComponentDeploymentRenderer,
  KubeAIModelRenderer,
  RayClusterRenderer,
  RayJobRenderer,
  AdmissionCheckRenderer,
  ProvisioningRequestRenderer,
  LocalQueueRenderer,
  ClusterQueueRenderer,
  KaiQueueRenderer,
  KaiPodGroupRenderer,
  CronJobRenderer,
  CronWorkflowRenderer,
  HPARenderer,
  CustomResourceDefinitionRenderer,
  NodeRenderer,
  PVCRenderer,
  RolloutRenderer,
  AnalysisRunRenderer,
  AnalysisTemplateRenderer,
  ExperimentRenderer,
  CertificateRenderer,
  WorkflowRenderer,
  PersistentVolumeRenderer,
  StorageClassRenderer,
  CertificateRequestRenderer,
  CertificateSigningRequestRenderer,
  ClusterIssuerRenderer,
  IssuerRenderer,
  OrderRenderer,
  ChallengeRenderer,
  GatewayRenderer,
  GatewayClassRenderer,
  ListenerSetRenderer,
  BackendTLSPolicyRenderer,
  ReferenceGrantRenderer,
  HTTPRouteRenderer,
  GRPCRouteRenderer,
  SimpleRouteRenderer,
  SealedSecretRenderer,
  WorkflowTemplateRenderer,
  NetworkPolicyRenderer,
  CiliumNetworkPolicyRenderer,
  ClusterNetworkPolicyRenderer,
  PodDisruptionBudgetRenderer,
  ServiceAccountRenderer,
  NamespaceRenderer,
  RoleRenderer,
  RoleBindingRenderer,
  WebhookConfigRenderer,
  ValidatingAdmissionPolicyRenderer,
  ValidatingAdmissionPolicyBindingRenderer,
  MutatingAdmissionPolicyRenderer,
  MutatingAdmissionPolicyBindingRenderer,
  EventRenderer,
  EndpointSliceRenderer,
  GenericRenderer,
  GitRepositoryRenderer,
  ExternalArtifactRenderer,
  ArtifactGeneratorRenderer,
  FluxInstanceRenderer,
  FluxReportRenderer,
  ResourceSetRenderer,
  ResourceSetInputProviderRenderer,
  OCIRepositoryRenderer,
  HelmRepositoryRenderer,
  KustomizationRenderer,
  FluxHelmReleaseRenderer,
  AlertRenderer,
  ArgoApplicationRenderer,
  VulnerabilityReportRenderer,
  ConfigAuditReportRenderer,
  ExposedSecretReportRenderer,
  ClusterComplianceReportRenderer,
  SbomReportRenderer,
  KarpenterNodePoolRenderer,
  KarpenterNodeClaimRenderer,
  KarpenterEC2NodeClassRenderer,
  KedaScaledObjectRenderer,
  KedaScaledJobRenderer,
  KedaTriggerAuthRenderer,
  VPARenderer,
  ServiceMonitorRenderer,
  PrometheusRuleRenderer,
  PodMonitorRenderer,
  PolicyReportRenderer,
  KyvernoPolicyRenderer,
  KyvernoValidatingPolicyRenderer,
  KyvernoImageValidatingPolicyRenderer,
  KyvernoMutatingPolicyRenderer,
  KyvernoGeneratingPolicyRenderer,
  KyvernoDeletingPolicyRenderer,
  CNPGObjectStoreRenderer,
  CNPGDatabaseRenderer,
  CNPGPublicationRenderer,
  CNPGSubscriptionRenderer,
  CNPGDatabaseRoleRenderer,
  CNPGImageCatalogRenderer,
  KyvernoGlobalContextRenderer,
  KyvernoUpdateRequestRenderer,
  KyvernoEphemeralReportRenderer,
  getKyvernoGlobalContextStatus,
  KyvernoPolicyExceptionRenderer,
  KyvernoCleanupPolicyRenderer,
  VeleroBackupRenderer,
  VeleroRestoreRenderer,
  VeleroScheduleRenderer,
  VeleroBSLRenderer,
  VeleroBackupRepositoryRenderer,
  VeleroVSLRenderer,
  CNPGClusterRenderer,
  CNPGBackupRenderer,
  CNPGScheduledBackupRenderer,
  CNPGPoolerRenderer,
  ExternalSecretRenderer,
  PushSecretRenderer,
  ClusterExternalSecretRenderer,
  SecretStoreRenderer,
  IstioVirtualServiceRenderer,
  IstioDestinationRuleRenderer,
  IstioGatewayRenderer,
  IstioServiceEntryRenderer,
  IstioPeerAuthenticationRenderer,
  IstioAuthorizationPolicyRenderer,
  KnativeServiceRenderer,
  KnativeRevisionRenderer,
  KnativeRouteRenderer,
  KnativeConfigurationRenderer,
  KnativeIngressRenderer,
  KnativeCertificateRenderer,
  ServerlessServiceRenderer,
  BrokerRenderer,
  TriggerRenderer,
  EventTypeRenderer,
  ChannelRenderer,
  InMemoryChannelRenderer,
  SubscriptionRenderer,
  PingSourceRenderer,
  ApiServerSourceRenderer,
  ContainerSourceRenderer,
  SinkBindingRenderer,
  SequenceRenderer,
  ParallelRenderer,
  DomainMappingRenderer,
  IngressClassRenderer,
  PriorityClassRenderer,
  RuntimeClassRenderer,
  LeaseRenderer,
  LimitRangeRenderer,
  TraefikIngressRouteRenderer,
  TraefikMiddlewareRenderer,
  TraefikServiceRenderer,
  TraefikTLSOptionRenderer,
  TraefikServersTransportRenderer,
  ContourHTTPProxyRenderer,
  CAPIClusterRenderer,
  CAPIMachineRenderer,
  CAPIMachineDeploymentRenderer,
  CAPIKubeadmControlPlaneRenderer,
  CAPIMachineSetRenderer,
  CAPIMachinePoolRenderer,
  CAPIClusterClassRenderer,
  CAPIMachineHealthCheckRenderer,
  CAPIMachineDrainRuleRenderer,
  CAPIKubeadmConfigRenderer,
  AWSManagedControlPlaneRenderer,
  AWSManagedMachinePoolRenderer,
  AWSMachineRenderer,
  AWSMachineTemplateRenderer,
  AWSManagedClusterRenderer,
  GCPManagedControlPlaneRenderer,
  GCPManagedMachinePoolRenderer,
  GCPMachineRenderer,
  AzureManagedControlPlaneRenderer,
  AzureManagedMachinePoolRenderer,
  AzureMachineRenderer,
  ManagedResourceRenderer,
  CompositeRenderer,
  CrossplanePackageRenderer,
  CrossplaneProviderConfigRenderer,
  CompositionRenderer,
  CompositionRevisionRenderer,
  XRDRenderer,
  ResourceClaimRenderer,
  ResourceClaimTemplateRenderer,
  DeviceClassRenderer,
  ResourceSliceRenderer,
  NvidiaClusterPolicyRenderer,
  NvidiaDriverRenderer,
  CalicoHostEndpointRenderer,
  CalicoIPPoolRenderer,
  CalicoNetworkPolicyRenderer,
  CalicoTierRenderer,
} from '../resources/renderers'
import type { ComposedRefStatus } from '../resources/renderers/CompositeRenderer'
import {
  getCrossplaneStatus,
  getCrossplanePauseState,
  getProviderStatus,
  getProviderConfigStatus,
  isManagedResource,
  isComposite,
  isClaim,
} from '../resources/resource-utils-crossplane'
import type { SelectedResource, Relationships, ResourceRef, SecretCertificateInfo, CertificateSigningRequestDetails, SecretValuesWithheld, ResolvedEnvFrom, TimelineEvent, HPADiagnosis, WorkloadPodInfo } from '../../types'
import type { CopyHandler } from '../ui/drawer-components'
import { AlertBanner } from '../ui/drawer-components'
import { replicaScalers } from '../../utils/replica-scalers'
import type { ScalerDiagnosis } from '../resources/renderers/WorkloadRenderer'

/**
 * Override map letting each platform consumer swap in its own renderer components.
 * Each override receives only the props that ResourceRendererDispatch passes at its
 * call site — a subset of the base renderer's full props. The override is responsible
 * for wiring any additional behavior (metrics, exec, port-forward, scale, etc.) internally.
 *
 * When an override is not provided, the base (shared) renderer is used.
 */
export interface RendererOverrides {
  // kagent Agent: the host reads the AgentTemplate and Harness it references,
  // and may add a Sessions section.
  KagentAgentRenderer?: React.ComponentType<{ data: any; onNavigate?: (ref: ResourceRef) => void }>
  CustomResourceDefinitionRenderer?: React.ComponentType<{
    data: any
    onNavigate?: (ref: ResourceRef) => void
  }>

  OpenTelemetryCollectorRenderer?: React.ComponentType<{ data: any; onNavigate?: (ref: ResourceRef) => void; active?: boolean }>
  FluxHelmReleaseRenderer?: React.ComponentType<React.ComponentProps<typeof FluxHelmReleaseRenderer>>
  JobRenderer?: React.ComponentType<{ data: any; onNavigate?: (ref: ResourceRef) => void; sourceSection?: React.ReactNode }>
  JobSetRenderer?: React.ComponentType<{ data: any; onNavigate?: (ref: ResourceRef) => void }>
  RayJobRenderer?: React.ComponentType<{ data: any; onNavigate?: (ref: ResourceRef) => void }>
  RayClusterRenderer?: React.ComponentType<{ data: any; onNavigate?: (ref: ResourceRef) => void }>
  RayServiceRenderer?: React.ComponentType<{ data: any; onNavigate?: (ref: ResourceRef) => void }>
  KueueWorkloadRenderer?: React.ComponentType<{ data: any; onNavigate?: (ref: ResourceRef) => void; relationships?: Relationships }>
  LocalQueueRenderer?: React.ComponentType<{ data: any; onNavigate?: (ref: ResourceRef) => void }>
  ClusterQueueRenderer?: React.ComponentType<{ data: any; onNavigate?: (ref: ResourceRef) => void }>
  PodRenderer?: React.ComponentType<{
    data: any; onCopy: CopyHandler; copied: string | null
    onNavigate?: (ref: ResourceRef) => void
    onOpenLogs?: (podName: string, containerName: string) => void
    resolvedEnvFrom?: ResolvedEnvFrom
    expanded?: boolean
    view?: 'overview' | 'config'
    relationships?: Relationships
    trackedBy?: string
    events?: TimelineEvent[]
    eventsLoading?: boolean
    eventsError?: Error | null
    leadContent?: React.ReactNode
    introContent?: React.ReactNode
    onSwitchToConfig?: () => void
    onSwitchToMetrics?: () => void
    onSwitchToTimeline?: () => void
    onSwitchToLogs?: () => void
    extraFooter?: React.ReactNode
  }>
  NodeRenderer?: React.ComponentType<{
    data: any; relationships?: Relationships; expanded?: boolean
  }>
  LonghornVolumeRenderer?: React.ComponentType<{ data: any }>
  KarpenterNodePoolRenderer?: React.ComponentType<{
    data: any
    onNavigate?: (ref: ResourceRef) => void
  }>
  ServiceRenderer?: React.ComponentType<{
    data: any; onCopy: CopyHandler; copied: string | null
    onNavigate?: (ref: ResourceRef) => void
  }>
  WorkloadRenderer?: React.ComponentType<{
    kind: string; data: any
    onNavigate?: (ref: ResourceRef) => void
    relationships?: Relationships
    scaleBlockedBy?: ResourceRef[]
    scalerDiagnostics?: ScalerDiagnosis[]
    workloadPods?: WorkloadPodInfo[]
    sourceSection?: React.ReactNode
  }>
  // Optional override for Crossplane Composite / Claim — host wraps the
  // package renderer to fan out per-composed-ref status fetches via React Query.
  CompositeRenderer?: React.ComponentType<{
    data: any
    onNavigate?: (ref: ResourceRef) => void
    composedRefStatuses?: Map<string, ComposedRefStatus>
  }>
  // CNPG Publication / Subscription: the host resolves the PostgreSQL-side
  // names in their spec back to the CRs that declare them. Database and
  // ImageCatalog get the reverse lookup, which the API only models one way.
  CNPGImageCatalogRenderer?: React.ComponentType<{ data: any; onNavigate?: (ref: ResourceRef) => void }>
  CNPGDatabaseRenderer?: React.ComponentType<{ data: any; onNavigate?: (ref: ResourceRef) => void }>
  CNPGPublicationRenderer?: React.ComponentType<{ data: any; onNavigate?: (ref: ResourceRef) => void }>
  CNPGSubscriptionRenderer?: React.ComponentType<{ data: any; onNavigate?: (ref: ResourceRef) => void }>
  // CNPG Cluster: the host wraps it to add the reverse lookup of declarative
  // objects, which needs three list fetches.
  CNPGClusterRenderer?: React.ComponentType<{
    data: any
    onNavigate?: (ref: ResourceRef) => void
  }>
  // CNPG ObjectStore: the host wraps the package renderer to add the reverse
  // lookup (which Clusters back up here), which needs a Cluster list fetch.
  CNPGObjectStoreRenderer?: React.ComponentType<{
    data: any
    onNavigate?: (ref: ResourceRef) => void
  }>
  /** Host-injected: adds the request path of each rule (GET /api/traefik/routes). */
  TraefikIngressRouteRenderer?: React.ComponentType<{
    data: any
    onNavigate?: (ref: ResourceRef) => void
  }>
  /** Host-injected: adds which IngressRoutes use the Middleware. */
  TraefikMiddlewareRenderer?: React.ComponentType<{
    data: any
    onNavigate?: (ref: ResourceRef) => void
  }>
  /** Host-injected: wires the HelmChart drawer's "Open Helm release" link. */
  K3sHelmChartRenderer?: React.ComponentType<{
    data: any
    onNavigate?: (ref: ResourceRef) => void
  }>
  /** Host-injected: feeds Nodes to the Plan drawer's per-node progress. */
  UpgradePlanRenderer?: React.ComponentType<{
    data: any
    onNavigate?: (ref: ResourceRef) => void
  }>
  /** Host-injected: adds the Pods that mount this class and their mount state. */
  SecretProviderClassRenderer?: React.ComponentType<Pick<SecretProviderClassRendererProps, 'data' | 'onNavigate'>>
  /** Host-injected: adds the Backups-stored-here lookup to a storage location. */
  VeleroBSLRenderer?: React.ComponentType<{
    data: any
    onNavigate?: (ref: ResourceRef) => void
  }>
  /** Host-injected: adds the storage location's health to a backup, and the
   *  on-demand fetch for the messages behind its error/warning counts. */
  VeleroBackupRenderer?: React.ComponentType<{ data: any; onNavigate?: (ref: ResourceRef) => void }>
  /** Host-injected: adds the on-demand fetch for the messages behind a
   *  restore's error and warning counts. */
  VeleroRestoreRenderer?: React.ComponentType<{ data: any; onNavigate?: (ref: ResourceRef) => void }>
  /** Host-injected: adds the schedule's reading and recent runs from the Velero workspace endpoint. */
  VeleroScheduleRenderer?: React.ComponentType<{ data: any; onNavigate?: (ref: ResourceRef) => void }>
  // Kyverno policy coverage: the host fetches /api/policy/policies/... and
  // renders the section, which the policy renderers accept as a slot. One
  // override serves all six policy renderers — they differ in what the policy
  // declares, not in what its results look like.
  KyvernoPolicyCoverage?: React.ComponentType<{
    data: any
    onNavigate?: (ref: ResourceRef) => void
  }>
  // Work a generate / mutate-existing policy has queued and not finished. The
  // requests have their own page; the count belongs here because the failure
  // this catches is a backlog, and nobody watches a page that is usually empty.
  KyvernoPolicyQueued?: React.ComponentType<{ data: any }>
  // ServiceAccount reverse-lookup: the host fetches /api/rbac/subject/... and
  // feeds the result into the base renderer via this wrapper.
  ServiceAccountRenderer?: React.ComponentType<{
    data: any
    onNavigate?: (ref: ResourceRef) => void
  }>
  // Role / ClusterRole reverse-lookup: host fetches /api/rbac/role/... so the
  // detail page can show "who is bound to this role".
  RoleRenderer?: React.ComponentType<{
    data: any
    onNavigate?: (ref: ResourceRef) => void
  }>
  // SealedSecret controller and sealing keys: host fetches /sealedsecrets/controller.
  SealedSecretRenderer?: React.ComponentType<{
    data: any
    onNavigate?: (ref: ResourceRef) => void
  }>
  // RoleBinding inline rules preview: host fetches the referenced Role/
  // ClusterRole's rules so the binding view can show what's granted without
  // a navigation step.
  RoleBindingRenderer?: React.ComponentType<{
    data: any
    onNavigate?: (ref: ResourceRef) => void
  }>
  // Namespace RBAC summary: host fetches /api/rbac/namespace/{ns} so the
  // namespace page can show bindings configured here without falling
  // through to GenericRenderer.
  CAPIClusterRenderer?: React.ComponentType<{
    data: any
    onNavigate?: (ref: ResourceRef) => void
  }>
  NamespaceRenderer?: React.ComponentType<{
    data: any
    onNavigate?: (ref: ResourceRef) => void
  }>
  // HPA: host wraps the base renderer to add Prometheus-backed replicas /
  // metric charts below the static spec data.
  HPARenderer?: React.ComponentType<{
    data: any
    onNavigate?: (ref: ResourceRef) => void
    hpaDiagnosis?: HPADiagnosis
  }>
  // PVC: host wraps the base renderer to add a kubelet-derived usage gauge
  // when Prometheus is scraping kubelet endpoints.
  // HTTPRoute: host reads the parent Gateways so hostnames open with the
  // scheme their listeners serve.
  GatewayRenderer?: React.ComponentType<{ data: any; onNavigate?: (ref: ResourceRef) => void }>
  HTTPRouteRenderer?: React.ComponentType<{ data: any; onNavigate?: (ref: ResourceRef) => void }>
  // VPA: host reads the target workload so recommendations sit beside its
  // declared requests.
  VPARenderer?: React.ComponentType<{ data: any; onNavigate?: (ref: ResourceRef) => void }>
  PVCRenderer?: React.ComponentType<{
    data: any
    onNavigate?: (ref: ResourceRef) => void
  }>
  // Rollout: host probes /api/rollouts/.../capabilities and wires the
  // promote / abort / skip-step mutations into the action row.
  RolloutRenderer?: React.ComponentType<{
    data: any
    onNavigate?: (ref: ResourceRef) => void
    sourceSection?: React.ReactNode
  }>
  ValidatingAdmissionPolicyRenderer?: React.ComponentType<{
    data: any
    onNavigate?: (ref: ResourceRef) => void
  }>
  ValidatingAdmissionPolicyBindingRenderer?: React.ComponentType<{
    data: any
    onNavigate?: (ref: ResourceRef) => void
  }>
  MutatingAdmissionPolicyRenderer?: React.ComponentType<{
    data: any
    onNavigate?: (ref: ResourceRef) => void
  }>
  MutatingAdmissionPolicyBindingRenderer?: React.ComponentType<{
    data: any
    onNavigate?: (ref: ResourceRef) => void
  }>
}

// Known resource types with specific renderers (module-level to avoid re-allocation)
// Traefik plurals; other CRDs also name plurals like middlewares, so each is gated on Traefik's groups.
const TRAEFIK_PLURALS = ['ingressroutes', 'ingressroutetcps', 'ingressrouteudps', 'middlewares', 'middlewaretcps', 'traefikservices', 'serverstransports', 'serverstransporttcps', 'tlsoptions']

const KNOWN_KINDS = new Set([
  'clusterprofiles', 'profiles', 'clustersummaries', 'sveltosclusters',
  'clusterconfigurations', 'clusterreports', 'clustersets', 'sets', 'classifiers',
  'customresourcedefinitions',
  'kafkaconnectors', 'kafkas', 'kafkanodepools',
  'volumesnapshots', 'volumesnapshotcontents', 'volumesnapshotclasses',
  'volumeattachments',
  'ipaddresspools', 'l2advertisements', 'bgpadvertisements', 'bgppeers', 'configurationstates',
  'agents',
  'opentelemetrycollectors', 'instrumentations',
  'canaries', 'metrictemplates',
  'helmcharts', 'helmchartconfigs',
  'plans',
  'secretproviderclasses',
  'pods', 'deployments', 'statefulsets', 'daemonsets', 'replicasets',
  'services', 'endpointslices', 'ingresses', 'configmaps', 'secrets', 'jobs', 'cronjobs', 'cronworkflows',
  'jobsets',
  'rayclusters', 'rayservices', 'rayjobs', 'inferenceservices', 'llminferenceservices', 'workloads', 'localqueues', 'clusterqueues', 'admissionchecks', 'provisioningrequests',
  'hpas', 'horizontalpodautoscalers', 'nodes', 'volumes', 'persistentvolumeclaims',
  'rollouts', 'analysisruns', 'analysistemplates', 'clusteranalysistemplates', 'experiments', 'certificates', 'workflows', 'persistentvolumes',
  'storageclasses', 'certificaterequests', 'clusterissuers', 'issuers',
  'orders', 'challenges', 'certificatesigningrequests',
  'gateways', 'gatewayclasses', 'httproutes', 'grpcroutes', 'tcproutes', 'tlsroutes', 'udproutes', 'listenersets', 'backendtlspolicies', 'referencegrants', 'sealedsecrets', 'workflowtemplates', 'clusterworkflowtemplates',
  'networkpolicies', 'networkpolicy',
  'globalnetworkpolicies', 'globalnetworkpolicy',
  'stagednetworkpolicies', 'stagednetworkpolicy',
  'stagedglobalnetworkpolicies', 'stagedglobalnetworkpolicy',
  'stagedkubernetesnetworkpolicies', 'stagedkubernetesnetworkpolicy',
  'ciliumnetworkpolicies', 'ciliumnetworkpolicy', 'ciliumclusterwidenetworkpolicies', 'ciliumclusterwidenetworkpolicy',
  'clusternetworkpolicies', 'clusternetworkpolicy',
  'poddisruptionbudgets', 'serviceaccounts', 'namespaces',
  'roles', 'clusterroles', 'rolebindings', 'clusterrolebindings',
  'events', 'gitrepositories', 'ocirepositories', 'helmrepositories', 'externalartifacts', 'artifactgenerators',
  'fluxinstances', 'fluxreports', 'resourcesets', 'resourcesetinputproviders',
  'kustomizations', 'helmreleases', 'alerts', 'applications',
  'nodepools', 'nodeclaims', 'ec2nodeclasses', 'scaledobjects', 'scaledjobs',
  'triggerauthentications', 'clustertriggerauthentications',
  'servicemonitors', 'prometheusrules', 'podmonitors',
  'policyreports', 'clusterpolicyreports', 'kyvernopolicies', 'clusterpolicies',
  // The API serves the legacy namespaced kind as `policies`. `kyvernopolicies`
  // is Radar's internal alias for it and is NOT a servable plural, so a URL
  // built from it 400s — the drawer has to know the real one.
  'policies',
  // Kyverno modern CEL family (policies.kyverno.io) + its namespaced twins.
  'validatingpolicies', 'namespacedvalidatingpolicies',
  'imagevalidatingpolicies', 'namespacedimagevalidatingpolicies',
  'mutatingpolicies', 'namespacedmutatingpolicies',
  'generatingpolicies', 'namespacedgeneratingpolicies',
  'deletingpolicies', 'namespaceddeletingpolicies',
  'policyexceptions', 'cleanuppolicies', 'clustercleanuppolicies',
  'resourceclaims', 'resourceclaimtemplates', 'deviceclasses', 'resourceslices',
  'nvidiadrivers',
  'hostendpoints', 'ippools', 'tiers',
  'vulnerabilityreports', 'configauditreports', 'exposedsecretreports',
  'rbacassessmentreports', 'clusterrbacassessmentreports',
  'clustercompliancereports', 'sbomreports', 'clustersbomreports',
  'infraassessmentreports', 'clusterinfraassessmentreports',
  'verticalpodautoscalers',
  'backups', 'restores', 'schedules', 'backupstoragelocations', 'volumesnapshotlocations',
  'backuprepositories',
  'externalsecrets', 'pushsecrets', 'clusterexternalsecrets', 'secretstores', 'clustersecretstores',
  'clusters', 'scheduledbackups', 'poolers', 'objectstores',
  'globalcontextentries', 'updaterequests', 'ephemeralreports', 'clusterephemeralreports',
  'databases', 'publications', 'imagecatalogs', 'clusterimagecatalogs', 'databaseroles',
  'virtualservices', 'destinationrules', 'serviceentries',
  'peerauthentications', 'authorizationpolicies',
  'mutatingwebhookconfigurations', 'validatingwebhookconfigurations',
  'validatingadmissionpolicies', 'validatingadmissionpolicybindings',
  'mutatingadmissionpolicies', 'mutatingadmissionpolicybindings',
  'ingressclasses', 'priorityclasses', 'runtimeclasses', 'leases', 'limitranges',
  'knativeservices', 'knativeconfigurations', 'knativerevisions', 'knativeroutes',
  'brokers', 'triggers', 'eventtypes', 'pingsources', 'apiserversources', 'containersources', 'sinkbindings',
  'channels', 'inmemorychannels', 'subscriptions', 'sequences', 'parallels',
  'knativeingresses', 'knativecertificates', 'serverlessservices', 'domainmappings',
  'ingressroutes', 'ingressroutetcps', 'ingressrouteudps',
  'middlewares', 'middlewaretcps', 'traefikservices',
  'serverstransports', 'serverstransporttcps', 'tlsoptions',
  'httpproxies',
  'machinedeployments', 'machines', 'machinesets', 'machinepools',
  'kubeadmcontrolplanes', 'clusterclasses', 'machinehealthchecks',
  'machinedrainrules', 'kubeadmconfigs', 'kubeadmconfigtemplates',
  'kubeadmcontrolplanetemplates',
  // AWS CAPI Infrastructure Provider
  'awsmanagedcontrolplanes', 'awsmanagedmachinepools', 'awsmachines',
  'awsmachinetemplates', 'awsmanagedclusters',
  // GCP CAPI Infrastructure Provider
  'gcpmanagedcontrolplanes', 'gcpmanagedmachinepools', 'gcpmachines',
  'gcpmachinetemplates', 'gcpmanagedclusters',
  // Azure CAPI Infrastructure Provider
  'azuremanagedcontrolplanes', 'azuremanagedmachinepools', 'azuremachines',
  'azuremachinetemplates', 'azuremanagedclusters',
  // Crossplane core (Managed Resources, Composites, and Claims are detected
  // dynamically by spec shape — their plurals are unbounded so they're handled
  // via fall-through, not enumerated in KNOWN_KINDS).
  'providers', 'providerconfigs',
  'compositeresourcedefinitions', 'compositions', 'compositionrevisions',
  'functions', 'configurations',
  // KAI Scheduler (group-gated to scheduling.run.ai so Volcano Queue/PodGroup
  // fall through cleanly to GenericRenderer).
  'queues', 'podgroups',
  // Gateway API Inference Extension & LeaderWorkerSet (group-gated)
  'inferencepools', 'inferenceobjectives', 'leaderworkersets',
  // Agentgateway (agentgateway.dev/v1alpha1), NVIDIA Dynamo (nvidia.com),
  // and KubeAI Model (kubeai.org/v1) — all strictly group/version-gated.
  'agentgatewaybackends', 'agentgatewaypolicies',
  'dynamographdeployments', 'dynamocomponentdeployments',
  'models',
])

// Cluster topology owns resources across the core, bootstrap, control-plane,
// and infrastructure contracts. Keep this explicit: a suffix/substring match
// would also accept unrelated groups such as extension.cluster.x-k8s.io.
const CAPI_TOPOLOGY_GROUPS = [
  'cluster.x-k8s.io',
  'bootstrap.cluster.x-k8s.io',
  'controlplane.cluster.x-k8s.io',
  'infrastructure.cluster.x-k8s.io',
] as const

function isCAPITopologyGroup(apiVersion?: string): boolean {
  return CAPI_TOPOLOGY_GROUPS.some(group => isApiGroup(apiVersion, group))
}

// ============================================================================
// RESOURCE CONTENT - Delegates to specific renderers
// ============================================================================

interface ResourceRendererDispatchProps {
  expanded?: boolean
  /** Whether the containing resource view is active; hosts can pause their reads. */
  active?: boolean
  resource: SelectedResource
  data: any
  relationships?: Relationships
  /** See RelatedResourcesSection. */
  trackedBy?: string
  certificateInfo?: SecretCertificateInfo
  certificateSigningRequest?: CertificateSigningRequestDetails
  sveltos?: SveltosResourceFacts
  secretValuesWithheld?: SecretValuesWithheld
  hpaDiagnosis?: HPADiagnosis
  scalerDiagnostics?: ScalerDiagnosis[]
  workloadPods?: WorkloadPodInfo[]
  onCopy: (text: string, key: string) => void
  copied: string | null
  onNavigate?: (ref: ResourceRef) => void
  onSaveSecretValue?: (yaml: string) => Promise<void>
  isSavingSecret?: boolean
  /** Set to false to skip common trailing sections (events, labels, annotations, metadata, metrics, related) */
  showCommonSections?: boolean
  /** Set to false to skip Prometheus charts (useful when a parent view has a dedicated Metrics tab) */
  showMetrics?: boolean
  /** When provided, container-level Logs buttons call this instead of opening the dock */
  onOpenLogs?: (podName: string, containerName: string) => void
  /** Resolved ConfigMap/Secret data for envFrom expansion in PodRenderer */
  resolvedEnvFrom?: ResolvedEnvFrom
  /** Platform-specific renderer overrides (e.g. with hooks for metrics, exec, port-forward) */
  rendererOverrides?: RendererOverrides
  /** Optional hint shown in the Events section (e.g. link to Timeline tab) */
  eventsHint?: React.ReactNode
  /** When provided, sidebar sections (related resources, events, labels, annotations, metadata) are passed to this render prop instead of being rendered inline */
  renderSidebar?: (sections: React.ReactNode) => React.ReactNode
  /** Additional overview content that belongs in the main content column after the resource renderer sections. */
  mainFooter?: React.ReactNode
  /** Workload source section rendered directly after the resource's Status section (before Policy / Vulnerabilities). */
  sourceSection?: React.ReactNode
  /** K8s events for the focused resource — always shown (no toggle hides them)
   *  so resource history can't go missing. */
  events?: TimelineEvent[]
  /** Whether events are still loading */
  eventsLoading?: boolean
  /** Resource update events (informer/historical diffs) — hidden behind a
   *  toggle in the Recent Events section because they can be very high-volume
   *  for a flapping resource. */
  updates?: TimelineEvent[]
  /** Errors from the events / updates queries — surfaced inline in the
   *  Recent Events section so a partial failure doesn't render as empty. */
  eventsError?: Error | null
  updatesError?: Error | null
  /** Render prop for Prometheus metrics charts — injected by the platform wrapper */
  renderMetrics?: (props: { kind: string; namespace: string; name: string }) => React.ReactNode
  /** Fullscreen Pod cockpit view & tab navigation callbacks */
  podView?: 'overview' | 'config'
  podLeadContent?: React.ReactNode
  podIntroContent?: React.ReactNode
  onSwitchToConfig?: () => void
  onSwitchToMetrics?: () => void
  onSwitchToTimeline?: () => void
  onSwitchToLogs?: () => void
}

export function ResourceRendererDispatch({
  active = true,
  expanded = false,
  resource,
  data,
  relationships,
  trackedBy,
  certificateInfo,
  certificateSigningRequest,
  sveltos,
  secretValuesWithheld,
  hpaDiagnosis,
  scalerDiagnostics,
  workloadPods,
  onCopy,
  copied,
  onNavigate,
  onSaveSecretValue,
  isSavingSecret,
  showCommonSections = true,
  showMetrics = true,
  onOpenLogs,
  eventsHint,
  renderSidebar,
  mainFooter,
  sourceSection,
  events,
  eventsLoading,
  updates,
  eventsError,
  updatesError,
  renderMetrics,
  podView,
  podLeadContent,
  podIntroContent,
  onSwitchToConfig,
  onSwitchToMetrics,
  onSwitchToTimeline,
  onSwitchToLogs,
  resolvedEnvFrom,
  rendererOverrides,
}: ResourceRendererDispatchProps) {
  const kind = resource.kind.toLowerCase()

  // Crossplane Managed Resources / Composites / Claims are detected by spec
  // shape because their plurals are unbounded (one CRD kind per provider
  // service). These flags suppress the GenericRenderer fall-through and route
  // to the right Crossplane renderer below.
  const isCrossplaneMR = isManagedResource(data)
  const isCrossplaneClaim = !isCrossplaneMR && isClaim(data)
  const isCrossplaneXR = !isCrossplaneMR && !isCrossplaneClaim && isComposite(data)

  // Crossplane plurals that collide with foreign CRDs — `configurations`
  // overlaps Knative serving.knative.dev/Configuration, `functions` could
  // collide with OpenFaaS, `compositions` is in this list because its
  // render line is apiVersion-gated. We add these to KNOWN_KINDS so the
  // Crossplane renderer wins on apiVersion match, but a foreign CR with
  // the same plural needs to fall through to GenericRenderer — otherwise
  // it renders blank (no Crossplane match + isKnownKind suppresses
  // generic). Only kinds whose render lines are apiVersion-gated belong
  // here; `providerconfigs`/`compositionrevisions`/`compositeresource-
  // definitions` are Crossplane-specific plurals with no realistic
  // collision and unguarded render lines, so including them would risk
  // double-render for foreign CRDs we'll never see.
  const isCollisionGatedKind =
    kind === 'providers' || kind === 'functions' || kind === 'configurations' || kind === 'compositions'
  const crossplaneApiVersionMatched = isCollisionGatedKind && (
    data?.apiVersion?.startsWith('pkg.crossplane.io/')
    || data?.apiVersion?.startsWith('apiextensions.crossplane.io/')
  )
  const crossplaneCollisionFallthrough = isCollisionGatedKind && !crossplaneApiVersionMatched

  // Kyverno's modern CEL family uses plurals generic enough that another
  // vendor could ship the same ones (`validatingpolicies`, `mutatingpolicies`,
  // `generatingpolicies`, ...), and `policyexceptions` collides with Kyverno
  // ITSELF — the same Kind and plural exists in both kyverno.io and
  // policies.kyverno.io with different spec shapes. Every render line below is
  // therefore group-gated, which means each needs the same fall-through the
  // Crossplane block documents above: without it a foreign CR with a colliding
  // plural matches no renderer and, being in KNOWN_KINDS, renders blank.
  const isKyvernoModernPlural = KYVERNO_MODERN_PLURALS.has(kind)
  const kyvernoModernMatched = isKyvernoModernPlural && isModernKyvernoPolicy(data)
  const isKyvernoLegacyExtraPlural = kind === 'cleanuppolicies' || kind === 'clustercleanuppolicies'
  const kyvernoLegacyExtraMatched =
    isKyvernoLegacyExtraPlural && data?.apiVersion?.startsWith('kyverno.io/')
  // PolicyException is served by both families; either group is a match.
  const isPolicyExceptionPlural = kind === 'policyexceptions'
  const policyExceptionMatched = isPolicyExceptionPlural && isAnyKyvernoPolicyException(data)
  const kyvernoCollisionFallthrough =
    (isKyvernoModernPlural && !kyvernoModernMatched) ||
    (isKyvernoLegacyExtraPlural && !kyvernoLegacyExtraMatched) ||
    (isPolicyExceptionPlural && !policyExceptionMatched)

  // Same shape as the Crossplane fall-through above: these Velero plurals are
  // in KNOWN_KINDS but their render lines are gated on the velero.io group, so
  // a foreign CR with the same plural (rancher/backup-restore-operator ships
  // restores.resources.cattle.io; several operators ship `schedules`) matches
  // no renderer AND is suppressed from GenericRenderer — i.e. renders blank.
  // `backups` is deliberately absent here — it is shared with CNPG, so both of
  // its render lines are positively group-gated and it falls through via
  // isGroupGatedKind below rather than through this Velero-only check.
  const isVeleroCollisionGatedKind =
    kind === 'restores' || kind === 'schedules'
    || kind === 'backupstoragelocations' || kind === 'volumesnapshotlocations'
    || kind === 'backuprepositories'
  const veleroCollisionFallthrough = isVeleroCollisionGatedKind && !isVeleroResource(data)

  // Same rule as the Crossplane block above, for the plurals shared by two
  // named operators: `clusters` (CNPG / CAPI — plus KubeBlocks, Redis/Valkey
  // and friends in the wild) and `backups` (CNPG / Velero). Both render lines
  // are positively apiVersion-gated, so a third CRD with the plural matches
  // neither and needs an explicit fall-through or the drawer renders blank.
  //
  // The CNPG declarative kinds and the barman-cloud ObjectStore extend the same
  // list: `databases`, `publications` and `subscriptions` are shipped by several
  // database operators, `objectstores` is a generic enough plural for any of
  // them, and `subscriptions` is Knative's as well. Adding a kind to KNOWN_KINDS
  // with a positively-gated render line and forgetting this list is what makes a
  // foreign CRD render a BLANK drawer rather than the generic one.
  // CAPI's `machines` and `machinesets` need the same protection because another
  // API group can publish either plural without inheriting CAPI presentation.
  const isFluxKind = ['gitrepositories', 'ocirepositories', 'helmrepositories', 'kustomizations', 'helmreleases', 'alerts'].includes(kind)
  const isFluxResource = getGitOpsTool(kind, apiVersionToGroup(data?.apiVersion)) === 'flux'
  const isTraefikResource = isApiGroup(data?.apiVersion, 'traefik.io') || isApiGroup(data?.apiVersion, 'traefik.containo.us')
  const isFluxOperatorKind = FLUX_OPERATOR_PLURALS.includes(kind)
  const isFluxOperatorResource = isFluxOperatorKind && isApiGroup(data?.apiVersion, FLUX_OPERATOR_GROUP)
  const sveltosProfile = isSveltosProfileKind(kind, apiVersionToGroup(data?.apiVersion))
  const sveltosSummary = kind === 'clustersummaries' && isApiGroup(data?.apiVersion, SVELTOS_CONFIG_GROUP)
  const sveltosCluster = kind === 'sveltosclusters' && isApiGroup(data?.apiVersion, SVELTOS_CLUSTER_GROUP)
  const sveltosClusterConfig = kind === 'clusterconfigurations' && isApiGroup(data?.apiVersion, SVELTOS_CONFIG_GROUP)
  const sveltosClusterReport = kind === 'clusterreports' && isApiGroup(data?.apiVersion, SVELTOS_CONFIG_GROUP)
  const sveltosClusterSet = (kind === 'clustersets' || kind === 'sets') && isApiGroup(data?.apiVersion, SVELTOS_CLUSTER_GROUP)
  const sveltosClassifier = kind === 'classifiers' && isApiGroup(data?.apiVersion, SVELTOS_CLUSTER_GROUP)
  const isSveltosDedicatedKind =
    sveltosProfile || sveltosSummary || sveltosCluster ||
    sveltosClusterConfig || sveltosClusterReport || sveltosClusterSet || sveltosClassifier
  const isGroupGatedKind =
    ['clusterprofiles', 'profiles', 'clustersummaries', 'sveltosclusters',
      'clusterconfigurations', 'clusterreports', 'clustersets', 'sets', 'classifiers'].includes(kind) ||
    kind === 'customresourcedefinitions' ||
    kind === 'kafkaconnectors' || kind === 'kafkas' || kind === 'kafkanodepools' ||
    ['volumesnapshots', 'volumesnapshotcontents', 'volumesnapshotclasses'].includes(kind) ||
    kind === 'volumeattachments' ||
    ['ipaddresspools', 'l2advertisements', 'bgpadvertisements', 'bgppeers', 'configurationstates'].includes(kind) ||
    kind === 'agents' ||
    ['opentelemetrycollectors', 'instrumentations'].includes(kind) ||
    ['canaries', 'metrictemplates'].includes(kind) ||
    TRAEFIK_PLURALS.includes(kind) ||
    ['helmcharts', 'helmchartconfigs'].includes(kind) ||
    kind === 'plans' ||
    kind === 'secretproviderclasses' ||
    kind === 'pushsecrets' ||
    isFluxKind || kind === 'applications' || kind === 'services' || kind === 'ingresses' || kind === 'certificates' || kind === 'gateways'
    || kind === 'httproutes' || kind === 'grpcroutes'
    || kind === 'listenersets' || kind === 'backendtlspolicies' || kind === 'referencegrants'
    || kind === 'clusters' || kind === 'backups' || kind === 'scheduledbackups' || kind === 'poolers'
    || kind === 'objectstores' || kind === 'databases' || kind === 'publications'
    || kind === 'subscriptions' || kind === 'imagecatalogs' || kind === 'clusterimagecatalogs' || kind === 'databaseroles' || kind === 'jobsets'
    || kind === 'policies' || kind === 'rollouts' || kind === 'experiments'
    || kind === 'rayjobs' || kind === 'rayclusters' || kind === 'rayservices' || kind === 'inferenceservices' || kind === 'llminferenceservices' || kind === 'admissionchecks' || kind === 'provisioningrequests'
    || kind === 'inferencepools' || kind === 'inferenceobjectives' || kind === 'leaderworkersets'
    || kind === 'agentgatewaybackends' || kind === 'agentgatewaypolicies'
    || kind === 'dynamographdeployments' || kind === 'dynamocomponentdeployments'
    || kind === 'models'
    || kind === 'machines' || kind === 'machinesets' || kind === 'workloads' || kind === 'localqueues' || kind === 'clusterqueues'
    || kind === 'queues' || kind === 'podgroups'
    || kind === 'validatingadmissionpolicies' || kind === 'validatingadmissionpolicybindings'
    || kind === 'mutatingadmissionpolicies' || kind === 'mutatingadmissionpolicybindings'
    || kind === 'certificatesigningrequests'
    || kind === 'externalartifacts' || kind === 'artifactgenerators'
    || kind === 'nodes' || kind === 'volumes'
    || isFluxOperatorKind
  const isCNPGApiVersion = isApiGroup(data?.apiVersion, CNPG_GROUP)
  const groupGatedMatched =
    (kind === 'customresourcedefinitions' && isApiGroup(data?.apiVersion, 'apiextensions.k8s.io')) ||
    (kind === 'kafkaconnectors' && isApiGroup(data?.apiVersion, 'kafka.strimzi.io')) ||
    (kind === 'kafkas' && isStrimziKafka(data)) ||
    (kind === 'kafkanodepools' && isStrimziKafkaNodePool(data)) ||
    (kind === 'volumesnapshots' && isVolumeSnapshot(data)) ||
    (kind === 'volumesnapshotcontents' && isVolumeSnapshotContent(data)) ||
    (kind === 'volumesnapshotclasses' && isVolumeSnapshotClass(data)) ||
    (kind === 'volumeattachments' && isVolumeAttachment(data)) ||
    (kind === 'ipaddresspools' && isMetalLBIPAddressPool(data)) ||
    (kind === 'l2advertisements' && isMetalLBL2Advertisement(data)) ||
    (kind === 'bgpadvertisements' && isMetalLBBGPAdvertisement(data)) ||
    (kind === 'bgppeers' && isMetalLBBGPPeer(data)) ||
    (kind === 'configurationstates' && isMetalLBConfigurationState(data)) ||
    (kind === 'agents' && isKagentAgent(data)) ||
    (kind === 'pushsecrets' && isApiGroup(data?.apiVersion, 'external-secrets.io')) ||
    (['opentelemetrycollectors', 'instrumentations'].includes(kind) && isApiGroup(data?.apiVersion, 'opentelemetry.io')) ||
    (['canaries', 'metrictemplates'].includes(kind) && isApiGroup(data?.apiVersion, 'flagger.app')) ||
    (TRAEFIK_PLURALS.includes(kind) && isTraefikResource) ||
    (['helmcharts', 'helmchartconfigs'].includes(kind) && isApiGroup(data?.apiVersion, K3S_HELM_GROUP)) ||
    (kind === 'plans' && isApiGroup(data?.apiVersion, UPGRADE_PLAN_GROUP)) ||
    (kind === 'secretproviderclasses' && isApiGroup(data?.apiVersion, SECRETS_STORE_GROUP)) ||
    (isFluxKind && isFluxResource)
    || (kind === 'applications' && isApiGroup(data?.apiVersion, 'argoproj.io'))
    || (kind === 'services' && (data?.apiVersion === 'v1' || isApiGroup(data?.apiVersion, 'serving.knative.dev')))
    || (kind === 'ingresses' && ['networking.k8s.io', 'extensions', 'networking.internal.knative.dev'].some(group => isApiGroup(data?.apiVersion, group)))
    || (kind === 'certificates' && ['cert-manager.io', 'networking.internal.knative.dev'].some(group => isApiGroup(data?.apiVersion, group)))
    || (kind === 'gateways' && ['gateway.networking.k8s.io', 'networking.istio.io'].some(group => isApiGroup(data?.apiVersion, group)))
    || (['httproutes', 'grpcroutes', 'listenersets', 'backendtlspolicies', 'referencegrants'].includes(kind) && isApiGroup(data?.apiVersion, 'gateway.networking.k8s.io')
      && !isBackendTLSPolicyV1Alpha2(data))
    || (kind === 'clusters' && (isCNPGApiVersion || isApiGroup(data?.apiVersion, 'cluster.x-k8s.io')))
    || (kind === 'backups' && (isCNPGApiVersion || isApiGroup(data?.apiVersion, 'velero.io')))
    || ((kind === 'scheduledbackups' || kind === 'poolers') && isCNPGApiVersion)
    || (kind === 'objectstores' && isApiGroup(data?.apiVersion, 'barmancloud.cnpg.io'))
    || ((kind === 'databases' || kind === 'publications' || kind === 'imagecatalogs'
      || kind === 'clusterimagecatalogs' || kind === 'databaseroles') && isCNPGApiVersion)
    || (kind === 'subscriptions'
      && (isCNPGApiVersion || isApiGroup(data?.apiVersion, 'messaging.knative.dev')))
    || (kind === 'policies' && isApiGroup(data?.apiVersion, 'kyverno.io'))
    || (kind === 'rollouts' && isArgoRolloutResource(data))
    // Katib (kubeflow.org) ships its own, unrelated Experiment CRD sharing
    // this plural — without this gate it got the Argo Rollouts Experiment
    // renderer's mostly-empty status view instead of its actual resource
    // details, the same collision shape as every other check in this block.
    || (kind === 'experiments' && isApiGroup(data?.apiVersion, 'argoproj.io'))
    || ((kind === 'machines' || kind === 'machinesets')
      && isApiGroup(data?.apiVersion, 'cluster.x-k8s.io'))
    || (kind === 'rayjobs' && data?.apiVersion === 'ray.io/v1')
    || (kind === 'rayclusters' && data?.apiVersion === 'ray.io/v1')
    || (kind === 'rayservices' && data?.apiVersion === 'ray.io/v1')
    || (kind === 'inferenceservices' && data?.apiVersion === 'serving.kserve.io/v1beta1')
    || (kind === 'llminferenceservices' && ['serving.kserve.io/v1alpha1', 'serving.kserve.io/v1alpha2'].includes(data?.apiVersion))
    || (kind === 'inferencepools' && (isApiGroup(data?.apiVersion, 'inference.networking.k8s.io') || isApiGroup(data?.apiVersion, 'inference.networking.x-k8s.io')))
    || (kind === 'inferenceobjectives' && (isApiGroup(data?.apiVersion, 'inference.networking.x-k8s.io') || isApiGroup(data?.apiVersion, 'llm-d.ai')))
    || (kind === 'leaderworkersets' && isApiGroup(data?.apiVersion, 'leaderworkerset.x-k8s.io'))
    || ((kind === 'agentgatewaybackends' || kind === 'agentgatewaypolicies') && isAgentgatewayResource(data))
    || (kind === 'dynamographdeployments' && isDynamoGraphDeployment(data))
    || (kind === 'dynamocomponentdeployments' && isDynamoComponentDeployment(data))
    || (kind === 'models' && isKubeAIModel(data))
    || (kind === 'jobsets' && isJobSetV1Alpha2(data))
    || (kind === 'workloads' && isApiGroup(data?.apiVersion, 'kueue.x-k8s.io'))
    || (kind === 'admissionchecks' && isKueueQueueResource(data))
    || (kind === 'provisioningrequests' && ['autoscaling.x-k8s.io/v1', 'autoscaling.x-k8s.io/v1beta1'].includes(data?.apiVersion))
    || ((kind === 'localqueues' || kind === 'clusterqueues') && isKueueQueueResource(data))
    || (kind === 'queues' && data?.apiVersion === 'scheduling.run.ai/v2')
    || (kind === 'podgroups' && data?.apiVersion === 'scheduling.run.ai/v2alpha2')
    || ((kind === 'validatingadmissionpolicies' || kind === 'validatingadmissionpolicybindings'
    || kind === 'mutatingadmissionpolicies' || kind === 'mutatingadmissionpolicybindings')
      && isApiGroup(data?.apiVersion, 'admissionregistration.k8s.io'))
    || (kind === 'certificatesigningrequests' && isCertificateSigningRequest(data))
    || (kind === 'externalartifacts' && isApiGroup(data?.apiVersion, 'source.toolkit.fluxcd.io'))
    || (kind === 'artifactgenerators' && isApiGroup(data?.apiVersion, 'source.extensions.fluxcd.io'))
    || (kind === 'nodes' && isCoreNode(data))
    || (kind === 'volumes' && isApiGroup(data?.apiVersion, LONGHORN_GROUP))
    || isFluxOperatorResource || isSveltosDedicatedKind
  const groupGatedFallthrough = isGroupGatedKind && !groupGatedMatched

  const calicoApiVersionMatched = isCalicoApiVersion(data?.apiVersion)
  const isCalicoPolicy = isCalicoPolicyKind(kind) && calicoApiVersionMatched
  const isCalicoStagedKubernetesPolicy =
    isCalicoPolicy && isCalicoStagedKubernetesNetworkPolicyKind(kind)
  const isCoreNetworkPolicy = isCoreNetworkPolicyKind(kind, data?.apiVersion, resource.group)
  const isCalicoHostEndpoint = kind === 'hostendpoints' && calicoApiVersionMatched
  const isCalicoIPPool = kind === 'ippools' && calicoApiVersionMatched
  const isCalicoTier = kind === 'tiers' && calicoApiVersionMatched
  const calicoCollisionFallthrough = (
    isCalicoPolicyKind(kind) || kind === 'hostendpoints' || kind === 'ippools' || kind === 'tiers'
  ) && !isCoreNetworkPolicy && !((isCalicoPolicy || isCalicoHostEndpoint || isCalicoIPPool || isCalicoTier))

  const nonCoreJobFallthrough = kind === 'jobs'
    && !!data?.apiVersion
    && !data.apiVersion.startsWith('batch/')

  const isKnownKind = KNOWN_KINDS.has(kind) || isCrossplaneMR || isCrossplaneClaim || isCrossplaneXR

  const JobComp = rendererOverrides?.JobRenderer ?? JobRenderer
  const KagentAgentComp = rendererOverrides?.KagentAgentRenderer ?? KagentAgentRenderer
  const FluxHelmReleaseComp = rendererOverrides?.FluxHelmReleaseRenderer ?? FluxHelmReleaseRenderer
  const JobSetComp = rendererOverrides?.JobSetRenderer ?? JobSetRenderer
  const RayJobComp = rendererOverrides?.RayJobRenderer ?? RayJobRenderer
  const RayClusterComp = rendererOverrides?.RayClusterRenderer ?? RayClusterRenderer
  const CollectorComp = rendererOverrides?.OpenTelemetryCollectorRenderer ?? OpenTelemetryCollectorRenderer
  const RayServiceComp = rendererOverrides?.RayServiceRenderer ?? RayServiceRenderer
  const KueueWorkloadComp = rendererOverrides?.KueueWorkloadRenderer ?? KueueWorkloadRenderer
  const LocalQueueComp = rendererOverrides?.LocalQueueRenderer ?? LocalQueueRenderer
  const ClusterQueueComp = rendererOverrides?.ClusterQueueRenderer ?? ClusterQueueRenderer
  const PodComp = rendererOverrides?.PodRenderer ?? PodRenderer
  const KarpenterNodePoolComp = rendererOverrides?.KarpenterNodePoolRenderer ?? KarpenterNodePoolRenderer
  const LonghornVolumeComp = rendererOverrides?.LonghornVolumeRenderer ?? LonghornVolumeRenderer
  const WorkloadComp = rendererOverrides?.WorkloadRenderer ?? WorkloadRenderer
  const NodeComp = rendererOverrides?.NodeRenderer ?? NodeRenderer
  const ServiceComp = rendererOverrides?.ServiceRenderer ?? ServiceRenderer
  const CompositeComp = rendererOverrides?.CompositeRenderer ?? CompositeRenderer
  const CNPGClusterComp = rendererOverrides?.CNPGClusterRenderer ?? CNPGClusterRenderer
  const CNPGImageCatalogComp = rendererOverrides?.CNPGImageCatalogRenderer ?? CNPGImageCatalogRenderer
  const CNPGDatabaseComp = rendererOverrides?.CNPGDatabaseRenderer ?? CNPGDatabaseRenderer
  const CNPGPublicationComp = rendererOverrides?.CNPGPublicationRenderer ?? CNPGPublicationRenderer
  const CNPGSubscriptionComp = rendererOverrides?.CNPGSubscriptionRenderer ?? CNPGSubscriptionRenderer
  const CNPGObjectStoreComp = rendererOverrides?.CNPGObjectStoreRenderer ?? CNPGObjectStoreRenderer
  const VeleroBSLComp = rendererOverrides?.VeleroBSLRenderer ?? VeleroBSLRenderer
  const SecretProviderClassComp = rendererOverrides?.SecretProviderClassRenderer ?? SecretProviderClassRenderer
  const TraefikIngressRouteComp = rendererOverrides?.TraefikIngressRouteRenderer ?? TraefikIngressRouteRenderer
  const TraefikMiddlewareComp = rendererOverrides?.TraefikMiddlewareRenderer ?? TraefikMiddlewareRenderer
  const K3sHelmChartComp = rendererOverrides?.K3sHelmChartRenderer ?? K3sHelmChartRenderer
  const UpgradePlanComp = rendererOverrides?.UpgradePlanRenderer ?? UpgradePlanRenderer
  const VeleroBackupComp = rendererOverrides?.VeleroBackupRenderer ?? VeleroBackupRenderer
  const VeleroRestoreComp = rendererOverrides?.VeleroRestoreRenderer ?? VeleroRestoreRenderer
  const VeleroScheduleComp = rendererOverrides?.VeleroScheduleRenderer ?? VeleroScheduleRenderer
  const KyvernoCoverageComp = rendererOverrides?.KyvernoPolicyCoverage
  const kyvernoCoverage = KyvernoCoverageComp ? (
    <KyvernoCoverageComp data={data} onNavigate={onNavigate} />
  ) : undefined
  const KyvernoQueuedComp = rendererOverrides?.KyvernoPolicyQueued
  const kyvernoQueued = KyvernoQueuedComp ? <KyvernoQueuedComp data={data} /> : undefined
  const ServiceAccountComp = rendererOverrides?.ServiceAccountRenderer ?? ServiceAccountRenderer
  const RoleComp = rendererOverrides?.RoleRenderer ?? RoleRenderer
  const SealedSecretComp = rendererOverrides?.SealedSecretRenderer ?? SealedSecretRenderer
  const RoleBindingComp = rendererOverrides?.RoleBindingRenderer ?? RoleBindingRenderer
  const NamespaceComp = rendererOverrides?.NamespaceRenderer ?? NamespaceRenderer
  const CAPIClusterComp = rendererOverrides?.CAPIClusterRenderer ?? CAPIClusterRenderer
  const CRDComp = rendererOverrides?.CustomResourceDefinitionRenderer ?? CustomResourceDefinitionRenderer
  const HPAComp = rendererOverrides?.HPARenderer ?? HPARenderer
  const PVCComp = rendererOverrides?.PVCRenderer ?? PVCRenderer
  const GatewayComp = rendererOverrides?.GatewayRenderer ?? GatewayRenderer
  const HTTPRouteComp = rendererOverrides?.HTTPRouteRenderer ?? HTTPRouteRenderer
  const VPAComp = rendererOverrides?.VPARenderer ?? VPARenderer
  const RolloutComp = rendererOverrides?.RolloutRenderer ?? RolloutRenderer
  const ValidatingAdmissionPolicyComp = rendererOverrides?.ValidatingAdmissionPolicyRenderer ?? ValidatingAdmissionPolicyRenderer
  const MutatingAdmissionPolicyComp = rendererOverrides?.MutatingAdmissionPolicyRenderer ?? MutatingAdmissionPolicyRenderer
  const ValidatingAdmissionPolicyBindingComp = rendererOverrides?.ValidatingAdmissionPolicyBindingRenderer ?? ValidatingAdmissionPolicyBindingRenderer
  const MutatingAdmissionPolicyBindingComp = rendererOverrides?.MutatingAdmissionPolicyBindingRenderer ?? MutatingAdmissionPolicyBindingRenderer
  const showsReflection = (kind === 'configmaps' || kind === 'secrets') && hasReflectorDetails(data, relationships?.reflection)
  const reflectionRefs = showsReflection ? [relationships?.reflection?.source, ...(relationships?.reflection?.mirrors ?? [])].filter((ref): ref is ResourceRef => !!ref) : []
  const withoutReflection = (refs: ResourceRef[] | undefined) => refs?.filter(ref => !reflectionRefs.some(mirror => mirror.kind === ref.kind && mirror.namespace === ref.namespace && mirror.name === ref.name && (mirror.group ?? '') === (ref.group ?? '')))
  const sidebarRelationships = showsReflection && relationships ? { ...relationships, configRefs: withoutReflection(relationships.configRefs), consumers: withoutReflection(relationships.consumers) } : relationships
  const scaleBlockedBy = replicaScalers(relationships?.scalers)
  const sourceHandledByRenderer =
    ['deployments', 'statefulsets', 'daemonsets', 'replicasets', 'cronjobs', 'workflows'].includes(kind) ||
    (kind === 'jobs' && !nonCoreJobFallthrough) ||
    (kind === 'rollouts' && isArgoRolloutResource(data))

  const isCardNativeRenderer =
    (kind === 'rayclusters' && data?.apiVersion === 'ray.io/v1') ||
    ((kind === 'workloads' || kind === 'localqueues' || kind === 'clusterqueues') && isApiGroup(data?.apiVersion, 'kueue.x-k8s.io'))
  const useFullscreenCards = !!renderSidebar

  // On fullscreen Pod pages, PodComp owns the 1->2->3 column Overview cockpit
  // and dedicated Config tab directly (no generic right-rail sidebar wrapper).
  if (kind === 'pods' && expanded && renderSidebar) {
    return (
      <PodComp
        data={data}
        expanded
        view={podView ?? 'overview'}
        onCopy={onCopy}
        copied={copied}
        onNavigate={onNavigate}
        onOpenLogs={onOpenLogs}
        resolvedEnvFrom={resolvedEnvFrom}
        relationships={sidebarRelationships}
        trackedBy={trackedBy}
        events={events}
        eventsLoading={eventsLoading}
        eventsError={eventsError}
        leadContent={podLeadContent}
        introContent={podIntroContent}
        onSwitchToConfig={onSwitchToConfig}
        onSwitchToMetrics={onSwitchToMetrics}
        onSwitchToTimeline={onSwitchToTimeline}
        onSwitchToLogs={onSwitchToLogs}
        extraFooter={mainFooter}
      />
    )
  }

  const sidebarContent = showCommonSections && (
    useFullscreenCards ? (
      <>
        <div className="min-w-0 rounded-xl border border-theme-border bg-theme-surface p-4 shadow-theme-sm [&>div]:border-0 [&>div]:pb-0 empty:hidden">
          <RelatedResourcesSection relationships={sidebarRelationships} onNavigate={onNavigate} kind={kind} trackedBy={trackedBy} />
        </div>
        {kind !== 'events' && (
          <div className="min-w-0 rounded-xl border border-theme-border bg-theme-surface p-4 shadow-theme-sm [&>div]:border-0 [&>div]:pb-0">
            <EventsSection fullscreen={!!renderSidebar} events={events || []} updates={updates || []} isLoading={eventsLoading ?? false} eventsError={eventsError ?? null} updatesError={updatesError ?? null} hint={eventsHint} />
          </div>
        )}
        <div className="min-w-0 rounded-xl border border-theme-border bg-theme-surface p-4 shadow-theme-sm space-y-3 empty:hidden">
          <LabelsSection data={data} />
          <AnnotationsSection data={data} />
          <MetadataSection data={data} onNavigate={onNavigate} />
        </div>
      </>
    ) : (
      <>
        <RelatedResourcesSection relationships={sidebarRelationships} onNavigate={onNavigate} kind={kind} trackedBy={trackedBy} />
        {kind !== 'events' && <EventsSection fullscreen={!!renderSidebar} events={events || []} updates={updates || []} isLoading={eventsLoading ?? false} eventsError={eventsError ?? null} updatesError={updatesError ?? null} hint={eventsHint} />}
        <LabelsSection data={data} />
        <AnnotationsSection data={data} />
        <MetadataSection data={data} onNavigate={onNavigate} />
      </>
    )
  )

  const renderSveltosRenderer = (sidebar?: React.ReactNode, extraFooter?: React.ReactNode) => {
    const props = { data, expanded, sidebar, extraFooter, onNavigate }
    if (sveltosProfile) return <SveltosProfileRenderer {...props} facts={sveltos?.profile} />
    if (sveltosSummary) return <SveltosClusterSummaryRenderer {...props} facts={sveltos?.summary} />
    if (sveltosCluster) return <SveltosClusterRenderer {...props} facts={sveltos?.cluster} />
    if (sveltosClusterConfig) return <SveltosClusterConfigurationRenderer {...props} facts={sveltos?.configuration} />
    if (sveltosClusterReport) return <SveltosClusterReportRenderer {...props} facts={sveltos?.report} />
    if (sveltosClusterSet) return <SveltosClusterSetRenderer {...props} />
    if (sveltosClassifier) return <SveltosClassifierRenderer {...props} />
    return null
  }

  const commonInfo = showCommonSections && (
    <>
      <AppInfoSection data={data} />
      <ExternalLinksSection data={data} />
    </>
  )

  if (isSveltosDedicatedKind && expanded && renderSidebar) {
    return renderSveltosRenderer(renderSidebar(sidebarContent), <>{commonInfo}{mainFooter}</>)
  }

  return (
    <div className={useFullscreenCards ? 'w-full @[960px]/fs-overview:flex @[960px]/fs-overview:items-start @[960px]/fs-overview:gap-4 p-4' : renderSidebar ? 'lg:flex' : ''}>
      <div className={clsx(
        useFullscreenCards
          ? clsx('min-w-0 space-y-4 @[960px]/fs-overview:flex-1', !isCardNativeRenderer && 'rounded-xl border border-theme-border bg-theme-surface p-5 shadow-theme-sm')
          : clsx('p-4 space-y-4', renderSidebar && 'lg:flex-1 lg:min-w-0')
      )}>
        {/* Kind-specific content - delegates to modular renderers */}
        {kind === 'pods' && <PodComp data={data} expanded={expanded} onCopy={onCopy} copied={copied} onNavigate={onNavigate} onOpenLogs={onOpenLogs} resolvedEnvFrom={resolvedEnvFrom} relationships={relationships} />}
        {['deployments', 'statefulsets', 'daemonsets'].includes(kind) && (
          <WorkloadComp
            kind={kind}
            data={data}
            onNavigate={onNavigate}
            relationships={relationships}
            scaleBlockedBy={scaleBlockedBy}
            scalerDiagnostics={scalerDiagnostics}
            workloadPods={workloadPods}
            sourceSection={sourceSection}
          />
        )}
        {kind === 'replicasets' && <ReplicaSetRenderer data={data} sourceSection={sourceSection} />}
        {kind === 'services' && data?.apiVersion === 'v1' && <ServiceComp data={data} onCopy={onCopy} copied={copied} onNavigate={onNavigate} />}
        {kind === 'endpointslices' && <EndpointSliceRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'ingresses' && (isApiGroup(data?.apiVersion, 'networking.k8s.io') || isApiGroup(data?.apiVersion, 'extensions')) && <IngressRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'configmaps' && <ConfigMapRenderer data={data} relationships={relationships} onNavigate={onNavigate} />}
        {kind === 'secrets' && <SecretRenderer data={data} relationships={relationships} onNavigate={onNavigate} certificateInfo={certificateInfo} valuesWithheld={secretValuesWithheld} resourceData={data} onSaveSecretValue={onSaveSecretValue} isSaving={isSavingSecret} />}
        {kind === 'jobs' && !nonCoreJobFallthrough && <JobComp data={data} onNavigate={onNavigate} sourceSection={sourceSection} />}
        {kind === 'rayjobs' && data?.apiVersion === 'ray.io/v1' && <RayJobComp data={data} onNavigate={onNavigate} />}
        {kind === 'rayclusters' && data?.apiVersion === 'ray.io/v1' && <RayClusterComp data={data} onNavigate={onNavigate} />}
        {kind === 'rayservices' && data?.apiVersion === 'ray.io/v1' && <RayServiceComp data={data} onNavigate={onNavigate} />}
        {kind === 'inferenceservices' && data?.apiVersion === 'serving.kserve.io/v1beta1' && <InferenceServiceRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'llminferenceservices' && ['serving.kserve.io/v1alpha1', 'serving.kserve.io/v1alpha2'].includes(data?.apiVersion) && <LLMInferenceServiceRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'inferencepools' && (isApiGroup(data?.apiVersion, 'inference.networking.k8s.io') || isApiGroup(data?.apiVersion, 'inference.networking.x-k8s.io')) && <InferencePoolRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'inferenceobjectives' && (isApiGroup(data?.apiVersion, 'inference.networking.x-k8s.io') || isApiGroup(data?.apiVersion, 'llm-d.ai')) && <InferenceObjectiveRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'leaderworkersets' && isApiGroup(data?.apiVersion, 'leaderworkerset.x-k8s.io') && <LeaderWorkerSetRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'agentgatewaybackends' && isAgentgatewayResource(data) && <AgentgatewayBackendRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'agentgatewaypolicies' && isAgentgatewayResource(data) && <AgentgatewayPolicyRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'dynamographdeployments' && isDynamoGraphDeployment(data) && <DynamoGraphDeploymentRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'dynamocomponentdeployments' && isDynamoComponentDeployment(data) && <DynamoComponentDeploymentRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'models' && isKubeAIModel(data) && <KubeAIModelRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'workloads' && isApiGroup(data?.apiVersion, 'kueue.x-k8s.io') && <KueueWorkloadComp data={data} onNavigate={onNavigate} relationships={relationships} />}
        {kind === 'admissionchecks' && isKueueQueueResource(data) && <AdmissionCheckRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'provisioningrequests' && ['autoscaling.x-k8s.io/v1', 'autoscaling.x-k8s.io/v1beta1'].includes(data?.apiVersion) && <ProvisioningRequestRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'localqueues' && isKueueQueueResource(data) && <LocalQueueComp data={data} onNavigate={onNavigate} />}
        {kind === 'clusterqueues' && isKueueQueueResource(data) && <ClusterQueueComp data={data} onNavigate={onNavigate} />}
        {kind === 'queues' && data?.apiVersion === 'scheduling.run.ai/v2' && <KaiQueueRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'podgroups' && data?.apiVersion === 'scheduling.run.ai/v2alpha2' && <KaiPodGroupRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'jobsets' && isJobSetV1Alpha2(data) && <JobSetComp data={data} onNavigate={onNavigate} />}
        {kind === 'cronjobs' && <CronJobRenderer data={data} onNavigate={onNavigate} sourceSection={sourceSection} />}
        {kind === 'cronworkflows' && <CronWorkflowRenderer data={data} onNavigate={onNavigate} />}
        {(kind === 'hpas' || kind === 'horizontalpodautoscalers') && <HPAComp data={data} onNavigate={onNavigate} hpaDiagnosis={hpaDiagnosis} />}
        {kind === 'nodes' && groupGatedMatched && <NodeComp data={data} relationships={relationships} expanded={expanded} />}
        {kind === 'volumes' && groupGatedMatched && <LonghornVolumeComp data={data} />}
        {kind === 'persistentvolumeclaims' && <PVCComp data={data} onNavigate={onNavigate} />}
        {kind === 'rollouts' && isArgoRolloutResource(data) && <RolloutComp data={data} onNavigate={onNavigate} sourceSection={sourceSection} />}
        {kind === 'analysisruns' && <AnalysisRunRenderer data={data} onNavigate={onNavigate} />}
        {(kind === 'analysistemplates' || kind === 'clusteranalysistemplates') && <AnalysisTemplateRenderer data={data} />}
        {kind === 'experiments' && isApiGroup(data?.apiVersion, 'argoproj.io') && <ExperimentRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'certificates' && isApiGroup(data?.apiVersion, 'cert-manager.io') && <CertificateRenderer data={data} />}
        {kind === 'workflows' && <WorkflowRenderer data={data} onNavigate={onNavigate} sourceSection={sourceSection} />}
        {kind === 'persistentvolumes' && <PersistentVolumeRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'storageclasses' && <StorageClassRenderer data={data} />}
        {kind === 'certificaterequests' && <CertificateRequestRenderer data={data} />}
        {kind === 'certificatesigningrequests' && isCertificateSigningRequest(data) && <CertificateSigningRequestRenderer data={data} details={certificateSigningRequest} />}
        {kind === 'clusterissuers' && <ClusterIssuerRenderer data={data} />}
        {kind === 'issuers' && <IssuerRenderer data={data} />}
        {kind === 'orders' && <OrderRenderer data={data} />}
        {kind === 'challenges' && <ChallengeRenderer data={data} />}
        {kind === 'gateways' && groupGatedMatched && (isApiGroup(data.apiVersion, 'networking.istio.io') ? <IstioGatewayRenderer data={data} /> : <GatewayComp data={data} onNavigate={onNavigate} />)}
        {kind === 'gatewayclasses' && <GatewayClassRenderer data={data} />}
        {kind === 'httproutes' && groupGatedMatched && <HTTPRouteComp data={data} onNavigate={onNavigate} />}
        {kind === 'grpcroutes' && groupGatedMatched && <GRPCRouteRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'listenersets' && groupGatedMatched && <ListenerSetRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'backendtlspolicies' && groupGatedMatched && <BackendTLSPolicyRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'referencegrants' && groupGatedMatched && <ReferenceGrantRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'tcproutes' && <SimpleRouteRenderer data={data} kind="TCPRoute" onNavigate={onNavigate} />}
        {kind === 'tlsroutes' && <SimpleRouteRenderer data={data} kind="TLSRoute" onNavigate={onNavigate} />}
        {kind === 'udproutes' && <SimpleRouteRenderer data={data} kind="UDPRoute" onNavigate={onNavigate} />}
        {kind === 'sealedsecrets' && <SealedSecretComp data={data} onNavigate={onNavigate} />}
        {(kind === 'workflowtemplates' || kind === 'clusterworkflowtemplates') && <WorkflowTemplateRenderer data={data} />}
        {isCoreNetworkPolicy && <NetworkPolicyRenderer data={data} />}
        {isCalicoStagedKubernetesPolicy && <NetworkPolicyRenderer data={data} staged />}
        {isCalicoPolicy && !isCalicoStagedKubernetesPolicy && <CalicoNetworkPolicyRenderer data={data} onNavigate={onNavigate} />}
        {(kind === 'ciliumnetworkpolicies' || kind === 'ciliumnetworkpolicy' || kind === 'ciliumclusterwidenetworkpolicies' || kind === 'ciliumclusterwidenetworkpolicy') && <CiliumNetworkPolicyRenderer data={data} />}
        {(kind === 'clusternetworkpolicies' || kind === 'clusternetworkpolicy') && <ClusterNetworkPolicyRenderer data={data} />}
        {kind === 'poddisruptionbudgets' && <PodDisruptionBudgetRenderer data={data} />}
        {kind === 'serviceaccounts' && <ServiceAccountComp data={data} onNavigate={onNavigate} />}
        {kind === 'namespaces' && <NamespaceComp data={data} onNavigate={onNavigate} />}
        {(kind === 'roles' || kind === 'clusterroles') && <RoleComp data={data} onNavigate={onNavigate} />}
        {(kind === 'rolebindings' || kind === 'clusterrolebindings') && <RoleBindingComp data={data} onNavigate={onNavigate} />}
        {kind === 'events' && <EventRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'gitrepositories' && isFluxResource && <GitRepositoryRenderer data={data} />}
        {kind === 'externalartifacts' && isApiGroup(data?.apiVersion, 'source.toolkit.fluxcd.io') && <ExternalArtifactRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'artifactgenerators' && isApiGroup(data?.apiVersion, 'source.extensions.fluxcd.io') && <ArtifactGeneratorRenderer data={data} onNavigate={onNavigate} />}
        {isSveltosDedicatedKind && renderSveltosRenderer()}
        {kind === 'fluxinstances' && isFluxOperatorResource && <FluxInstanceRenderer data={data} />}
        {kind === 'fluxreports' && isFluxOperatorResource && <FluxReportRenderer data={data} />}
        {kind === 'resourcesets' && isFluxOperatorResource && <ResourceSetRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'resourcesetinputproviders' && isFluxOperatorResource && <ResourceSetInputProviderRenderer data={data} />}
        {kind === 'ocirepositories' && isFluxResource && <OCIRepositoryRenderer data={data} />}
        {kind === 'helmrepositories' && isFluxResource && <HelmRepositoryRenderer data={data} />}
        {kind === 'kustomizations' && isFluxResource && <KustomizationRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'helmreleases' && isFluxResource && <FluxHelmReleaseComp data={data} onNavigate={onNavigate} />}
        {kind === 'alerts' && isFluxResource && <AlertRenderer data={data} />}
        {kind === 'applications' && isApiGroup(data?.apiVersion, 'argoproj.io') && <ArgoApplicationRenderer data={data} />}
        {kind === 'nodepools' && <KarpenterNodePoolComp data={data} onNavigate={onNavigate} />}
        {kind === 'nodeclaims' && <KarpenterNodeClaimRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'ec2nodeclasses' && <KarpenterEC2NodeClassRenderer data={data} />}
        {kind === 'scaledobjects' && <KedaScaledObjectRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'scaledjobs' && <KedaScaledJobRenderer data={data} onNavigate={onNavigate} />}
        {(kind === 'triggerauthentications' || kind === 'clustertriggerauthentications') && <KedaTriggerAuthRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'vulnerabilityreports' && <VulnerabilityReportRenderer data={data} />}
        {kind === 'configauditreports' && <ConfigAuditReportRenderer data={data} />}
        {kind === 'exposedsecretreports' && <ExposedSecretReportRenderer data={data} />}
        {(kind === 'rbacassessmentreports' || kind === 'clusterrbacassessmentreports' || kind === 'infraassessmentreports' || kind === 'clusterinfraassessmentreports') && <ConfigAuditReportRenderer data={data} />}
        {kind === 'clustercompliancereports' && <ClusterComplianceReportRenderer data={data} />}
        {(kind === 'sbomreports' || kind === 'clustersbomreports') && <SbomReportRenderer data={data} />}
        {kind === 'verticalpodautoscalers' && <VPAComp data={data} onNavigate={onNavigate} />}
        {kind === 'servicemonitors' && <ServiceMonitorRenderer data={data} />}
        {kind === 'prometheusrules' && <PrometheusRuleRenderer data={data} />}
        {kind === 'podmonitors' && <PodMonitorRenderer data={data} />}
        {(kind === 'policyreports' || kind === 'clusterpolicyreports') && <PolicyReportRenderer data={data} />}
        {(kind === 'kyvernopolicies'
          || (kind === 'policies' && isApiGroup(data?.apiVersion, 'kyverno.io'))
          || (kind === 'clusterpolicies' && !data?.apiVersion?.startsWith('nvidia.com/'))) && <KyvernoPolicyRenderer data={data} coverage={kyvernoCoverage} queued={kyvernoQueued} />}
        {(kind === 'clusterpolicies' && data?.apiVersion?.startsWith('nvidia.com/')) && <NvidiaClusterPolicyRenderer data={data} />}
        {/* Kyverno modern CEL family. Each Namespaced* twin shares its
            cluster-scoped counterpart's renderer — same spec, narrower scope. */}
        {kyvernoModernMatched && (kind === 'validatingpolicies' || kind === 'namespacedvalidatingpolicies') && <KyvernoValidatingPolicyRenderer data={data} coverage={kyvernoCoverage} />}
        {kyvernoModernMatched && (kind === 'imagevalidatingpolicies' || kind === 'namespacedimagevalidatingpolicies') && <KyvernoImageValidatingPolicyRenderer data={data} coverage={kyvernoCoverage} />}
        {kyvernoModernMatched && (kind === 'mutatingpolicies' || kind === 'namespacedmutatingpolicies') && <KyvernoMutatingPolicyRenderer data={data} coverage={kyvernoCoverage} />}
        {kyvernoModernMatched && (kind === 'generatingpolicies' || kind === 'namespacedgeneratingpolicies') && <KyvernoGeneratingPolicyRenderer data={data} coverage={kyvernoCoverage} />}
        {kyvernoModernMatched && (kind === 'deletingpolicies' || kind === 'namespaceddeletingpolicies') && <KyvernoDeletingPolicyRenderer data={data} coverage={kyvernoCoverage} />}
        {kind === 'globalcontextentries' && <KyvernoGlobalContextRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'updaterequests' && <KyvernoUpdateRequestRenderer data={data} onNavigate={onNavigate} />}
        {(kind === 'ephemeralreports' || kind === 'clusterephemeralreports') && <KyvernoEphemeralReportRenderer data={data} onNavigate={onNavigate} />}
        {policyExceptionMatched && <KyvernoPolicyExceptionRenderer data={data} />}
        {kyvernoLegacyExtraMatched && <KyvernoCleanupPolicyRenderer data={data} />}
        {kind === 'nvidiadrivers' && <NvidiaDriverRenderer data={data} />}
        {isCalicoHostEndpoint && <CalicoHostEndpointRenderer data={data} onNavigate={onNavigate} />}
        {isCalicoIPPool && <CalicoIPPoolRenderer data={data} />}
        {isCalicoTier && <CalicoTierRenderer data={data} />}
        {/* DRA (resource.k8s.io) */}
        {kind === 'resourceclaims' && <ResourceClaimRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'resourceclaimtemplates' && <ResourceClaimTemplateRenderer data={data} />}
        {kind === 'deviceclasses' && <DeviceClassRenderer data={data} />}
        {kind === 'resourceslices' && <ResourceSliceRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'objectstores' && isApiGroup(data.apiVersion, 'barmancloud.cnpg.io') && <CNPGObjectStoreComp data={data} onNavigate={onNavigate} />}
        {kind === 'databases' && isApiGroup(data.apiVersion, CNPG_GROUP) && <CNPGDatabaseComp data={data} onNavigate={onNavigate} />}
        {kind === 'publications' && isApiGroup(data.apiVersion, CNPG_GROUP) && <CNPGPublicationComp data={data} onNavigate={onNavigate} />}
        {kind === 'subscriptions' && isApiGroup(data.apiVersion, CNPG_GROUP) && <CNPGSubscriptionComp data={data} onNavigate={onNavigate} />}
        {kind === 'databaseroles' && isApiGroup(data.apiVersion, CNPG_GROUP) && <CNPGDatabaseRoleRenderer data={data} onNavigate={onNavigate} />}
        {(kind === 'imagecatalogs' || kind === 'clusterimagecatalogs') && isApiGroup(data.apiVersion, CNPG_GROUP) && <CNPGImageCatalogComp data={data} onNavigate={onNavigate} />}
        {kind === 'backups' && isApiGroup(data.apiVersion, CNPG_GROUP) && <CNPGBackupRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'backups' && isApiGroup(data.apiVersion, 'velero.io') && <VeleroBackupComp data={data} onNavigate={onNavigate} />}
        {kind === 'restores' && isVeleroResource(data) && <VeleroRestoreComp data={data} onNavigate={onNavigate} />}
        {kind === 'schedules' && isVeleroResource(data) && <VeleroScheduleComp data={data} onNavigate={onNavigate} />}
        {kind === 'backupstoragelocations' && isVeleroResource(data) && <VeleroBSLComp data={data} onNavigate={onNavigate} />}
        {kind === 'backuprepositories' && isVeleroResource(data) && <VeleroBackupRepositoryRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'volumesnapshotlocations' && isVeleroResource(data) && <VeleroVSLRenderer data={data} />}
        {kind === 'externalsecrets' && <ExternalSecretRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'pushsecrets' && isApiGroup(data?.apiVersion, 'external-secrets.io') && <PushSecretRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'clusterexternalsecrets' && <ClusterExternalSecretRenderer data={data} onNavigate={onNavigate} />}
        {(kind === 'secretstores' || kind === 'clustersecretstores') && <SecretStoreRenderer data={data} />}
        {kind === 'clusters' && isApiGroup(data?.apiVersion, CNPG_GROUP) && <CNPGClusterComp data={data} onNavigate={onNavigate} />}
        {kind === 'clusters' && isApiGroup(data?.apiVersion, 'cluster.x-k8s.io') && <CAPIClusterComp data={data} onNavigate={onNavigate} />}
        {kind === 'scheduledbackups' && isApiGroup(data?.apiVersion, CNPG_GROUP) && <CNPGScheduledBackupRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'poolers' && isApiGroup(data?.apiVersion, CNPG_GROUP) && <CNPGPoolerRenderer data={data} onNavigate={onNavigate} />}
        {/* Cluster API (CAPI) */}
        {'topology.cluster.x-k8s.io/owned' in (data?.metadata?.labels ?? {}) && isCAPITopologyGroup(data?.apiVersion) && (
          <AlertBanner
            variant="warning"
            title="Topology-controlled — this resource is managed by ClusterClass. Manual changes will be reconciled back."
          />
        )}
        {kind === 'machines' && isApiGroup(data?.apiVersion, 'cluster.x-k8s.io') && <CAPIMachineRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'machinedeployments' && <CAPIMachineDeploymentRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'machinesets' && isApiGroup(data?.apiVersion, 'cluster.x-k8s.io') && <CAPIMachineSetRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'machinepools' && <CAPIMachinePoolRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'kubeadmcontrolplanes' && <CAPIKubeadmControlPlaneRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'clusterclasses' && <CAPIClusterClassRenderer data={data} />}
        {kind === 'machinehealthchecks' && <CAPIMachineHealthCheckRenderer data={data} />}
        {kind === 'machinedrainrules' && <CAPIMachineDrainRuleRenderer data={data} />}
        {(kind === 'kubeadmconfigs' || kind === 'kubeadmconfigtemplates') && <CAPIKubeadmConfigRenderer data={data} />}
        {/* AWS CAPI Infrastructure Provider */}
        {kind === 'awsmanagedcontrolplanes' && <AWSManagedControlPlaneRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'awsmanagedmachinepools' && <AWSManagedMachinePoolRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'awsmachines' && <AWSMachineRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'awsmachinetemplates' && <AWSMachineTemplateRenderer data={data} />}
        {kind === 'awsmanagedclusters' && <AWSManagedClusterRenderer data={data} />}
        {/* GCP CAPI Infrastructure Provider */}
        {kind === 'gcpmanagedcontrolplanes' && <GCPManagedControlPlaneRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'gcpmanagedmachinepools' && <GCPManagedMachinePoolRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'gcpmachines' && <GCPMachineRenderer data={data} onNavigate={onNavigate} />}
        {/* Azure CAPI Infrastructure Provider */}
        {kind === 'azuremanagedcontrolplanes' && <AzureManagedControlPlaneRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'azuremanagedmachinepools' && <AzureManagedMachinePoolRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'azuremachines' && <AzureMachineRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'virtualservices' && <IstioVirtualServiceRenderer data={data} onNavigate={onNavigate} serviceDomain={relationships?.istioServiceDomain} />}
        {kind === 'destinationrules' && <IstioDestinationRuleRenderer data={data} onNavigate={onNavigate} serviceDomain={relationships?.istioServiceDomain} />}
        {kind === 'serviceentries' && <IstioServiceEntryRenderer data={data} />}
        {kind === 'peerauthentications' && <IstioPeerAuthenticationRenderer data={data} />}
        {kind === 'authorizationpolicies' && <IstioAuthorizationPolicyRenderer data={data} />}
        {kind === 'mutatingwebhookconfigurations' && <WebhookConfigRenderer data={data} isMutating onNavigate={onNavigate} />}
        {kind === 'validatingwebhookconfigurations' && <WebhookConfigRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'validatingadmissionpolicies' && isApiGroup(data?.apiVersion, 'admissionregistration.k8s.io') && <ValidatingAdmissionPolicyComp data={data} onNavigate={onNavigate} />}
        {kind === 'mutatingadmissionpolicies' && isApiGroup(data?.apiVersion, 'admissionregistration.k8s.io') && <MutatingAdmissionPolicyComp data={data} onNavigate={onNavigate} />}
        {kind === 'validatingadmissionpolicybindings' && isApiGroup(data?.apiVersion, 'admissionregistration.k8s.io') && <ValidatingAdmissionPolicyBindingComp data={data} onNavigate={onNavigate} />}
        {kind === 'mutatingadmissionpolicybindings' && isApiGroup(data?.apiVersion, 'admissionregistration.k8s.io') && <MutatingAdmissionPolicyBindingComp data={data} onNavigate={onNavigate} />}
        {kind === 'ingressclasses' && <IngressClassRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'customresourcedefinitions' && isApiGroup(data?.apiVersion, 'apiextensions.k8s.io') && <CRDComp data={data} onNavigate={onNavigate} />}
        {kind === 'priorityclasses' && <PriorityClassRenderer data={data} />}
        {kind === 'runtimeclasses' && <RuntimeClassRenderer data={data} />}
        {kind === 'leases' && <LeaseRenderer data={data} />}
        {kind === 'limitranges' && <LimitRangeRenderer data={data} />}
        {/* Knative Serving */}
        {(kind === 'services' && isApiGroup(data?.apiVersion, 'serving.knative.dev')) && <KnativeServiceRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'knativeservices' && <KnativeServiceRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'knativeconfigurations' && <KnativeConfigurationRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'knativerevisions' && <KnativeRevisionRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'knativeroutes' && <KnativeRouteRenderer data={data} onNavigate={onNavigate} />}
        {(kind === 'ingresses' && isApiGroup(data?.apiVersion, 'networking.internal.knative.dev')) && <KnativeIngressRenderer data={data} />}
        {kind === 'knativeingresses' && <KnativeIngressRenderer data={data} />}
        {(kind === 'certificates' && isApiGroup(data?.apiVersion, 'networking.internal.knative.dev')) && <KnativeCertificateRenderer data={data} />}
        {kind === 'knativecertificates' && <KnativeCertificateRenderer data={data} />}
        {kind === 'serverlessservices' && <ServerlessServiceRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'domainmappings' && <DomainMappingRenderer data={data} onNavigate={onNavigate} />}
        {/* Knative Eventing */}
        {kind === 'brokers' && <BrokerRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'triggers' && <TriggerRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'pingsources' && <PingSourceRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'apiserversources' && <ApiServerSourceRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'containersources' && <ContainerSourceRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'sinkbindings' && <SinkBindingRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'eventtypes' && <EventTypeRenderer data={data} />}
        {kind === 'channels' && <ChannelRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'inmemorychannels' && <InMemoryChannelRenderer data={data} onNavigate={onNavigate} />}
        {/* Group-guarded: CNPG serves a `subscriptions` plural too, and without
            this an unrelated PostgreSQL Subscription rendered Knative's sections. */}
        {kind === 'subscriptions' && isApiGroup(data.apiVersion, 'messaging.knative.dev') && <SubscriptionRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'sequences' && <SequenceRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'parallels' && <ParallelRenderer data={data} onNavigate={onNavigate} />}

        {/* Traefik */}
        {kind === 'ingressroutes' && isTraefikResource && <TraefikIngressRouteComp data={data} onNavigate={onNavigate} />}
        {(kind === 'ingressroutetcps' || kind === 'ingressrouteudps') && isTraefikResource && <TraefikIngressRouteRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'middlewares' && isTraefikResource && <TraefikMiddlewareComp data={data} onNavigate={onNavigate} />}
        {kind === 'middlewaretcps' && isTraefikResource && <TraefikMiddlewareRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'traefikservices' && isTraefikResource && <TraefikServiceRenderer data={data} onNavigate={onNavigate} />}
        {(kind === 'serverstransports' || kind === 'serverstransporttcps') && isTraefikResource && <TraefikServersTransportRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'tlsoptions' && isTraefikResource && <TraefikTLSOptionRenderer data={data} />}

        {/* Contour */}
        {kind === 'httpproxies' && <ContourHTTPProxyRenderer data={data} onNavigate={onNavigate} />}

        {/* Crossplane — kind-dispatched for the static package/config kinds, spec-shape
            detected for MR/XR/Claim (their plurals are unbounded). */}
        {kind === 'providers' && data?.apiVersion?.startsWith('pkg.crossplane.io/') && <CrossplanePackageRenderer data={data} kindLabel="Provider" onNavigate={onNavigate} />}
        {kind === 'functions' && data?.apiVersion?.startsWith('pkg.crossplane.io/') && <CrossplanePackageRenderer data={data} kindLabel="Function" onNavigate={onNavigate} />}
        {kind === 'configurations' && data?.apiVersion?.startsWith('pkg.crossplane.io/') && <CrossplanePackageRenderer data={data} kindLabel="Configuration" onNavigate={onNavigate} />}
        {kind === 'providerconfigs' && <CrossplaneProviderConfigRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'compositeresourcedefinitions' && <XRDRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'compositions' && data?.apiVersion?.startsWith('apiextensions.crossplane.io/') && <CompositionRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'compositionrevisions' && <CompositionRevisionRenderer data={data} onNavigate={onNavigate} />}
        {isCrossplaneMR && <ManagedResourceRenderer data={data} onNavigate={onNavigate} />}
        {(isCrossplaneXR || isCrossplaneClaim) && <CompositeComp data={data} onNavigate={onNavigate} />}

        {kind === 'opentelemetrycollectors' && isApiGroup(data?.apiVersion, 'opentelemetry.io') && <CollectorComp data={data} onNavigate={onNavigate} active={active} />}
        {kind === 'kafkaconnectors' && isApiGroup(data?.apiVersion, 'kafka.strimzi.io') && <StrimziConnectorRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'kafkas' && isStrimziKafka(data) && <StrimziKafkaRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'kafkanodepools' && isStrimziKafkaNodePool(data) && <StrimziKafkaNodePoolRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'volumesnapshots' && isVolumeSnapshot(data) && <VolumeSnapshotRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'volumesnapshotcontents' && isVolumeSnapshotContent(data) && <VolumeSnapshotContentRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'volumesnapshotclasses' && isVolumeSnapshotClass(data) && <VolumeSnapshotClassRenderer data={data} />}
        {kind === 'volumeattachments' && isVolumeAttachment(data) && <VolumeAttachmentRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'ipaddresspools' && isMetalLBIPAddressPool(data) && <MetalLBIPAddressPoolRenderer data={data} />}
        {kind === 'l2advertisements' && isMetalLBL2Advertisement(data) && <MetalLBL2AdvertisementRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'bgpadvertisements' && isMetalLBBGPAdvertisement(data) && <MetalLBBGPAdvertisementRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'bgppeers' && isMetalLBBGPPeer(data) && <MetalLBBGPPeerRenderer data={data} />}
        {kind === 'configurationstates' && isMetalLBConfigurationState(data) && <MetalLBConfigurationStateRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'agents' && isKagentAgent(data) && <KagentAgentComp data={data} onNavigate={onNavigate} />}
        {kind === 'instrumentations' && isApiGroup(data?.apiVersion, 'opentelemetry.io') && <OpenTelemetryInstrumentationRenderer data={data} />}
        {kind === 'canaries' && isApiGroup(data?.apiVersion, 'flagger.app') && <FlaggerCanaryRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'metrictemplates' && isApiGroup(data?.apiVersion, 'flagger.app') && <FlaggerMetricTemplateRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'secretproviderclasses' && isApiGroup(data?.apiVersion, SECRETS_STORE_GROUP) && <SecretProviderClassComp data={data} onNavigate={onNavigate} />}
        {kind === 'helmcharts' && isApiGroup(data?.apiVersion, K3S_HELM_GROUP) && <K3sHelmChartComp data={data} onNavigate={onNavigate} />}
        {kind === 'helmchartconfigs' && isApiGroup(data?.apiVersion, K3S_HELM_GROUP) && <K3sHelmChartConfigRenderer data={data} onNavigate={onNavigate} />}
        {kind === 'plans' && isApiGroup(data?.apiVersion, UPGRADE_PLAN_GROUP) && <UpgradePlanComp data={data} onNavigate={onNavigate} />}

        {/* Generic renderer for CRDs and unknown resource types — also fires
            for known-plural collisions where no apiVersion-gated renderer
            matched (e.g. a Knative Configuration sharing the `configurations`
            plural with Crossplane Configuration). */}
        {(!isKnownKind || crossplaneCollisionFallthrough || kyvernoCollisionFallthrough || veleroCollisionFallthrough || groupGatedFallthrough || calicoCollisionFallthrough || nonCoreJobFallthrough) && <GenericRenderer data={data} />}
        {sourceSection && !sourceHandledByRenderer && sourceSection}

        {/* Common sections - can be disabled when parent handles them separately */}
        {showCommonSections && (
          <>
            {commonInfo}

            {/* Prometheus Metrics Charts — skip for Pending pods, and when parent has dedicated Metrics tab */}
            {showMetrics && renderMetrics && !(kind === 'pods' && data?.status?.phase === 'Pending') && !(kind === 'nodes' && !isCoreNode(data)) && (
              renderMetrics({ kind: data?.kind || resource.kind, namespace: resource.namespace, name: resource.name })
            )}

            {/* Sidebar sections rendered inline when no renderSidebar */}
            {!renderSidebar && sidebarContent}
          </>
        )}
        {mainFooter}
      </div>
      {renderSidebar && sidebarContent && renderSidebar(sidebarContent)}
    </div>
  )
}

// ============================================================================
// RESOURCE STATUS HELPER
// ============================================================================

// Coarse health hint for the per-resource Diagnose entry point: should the action
// read as an urgent "Diagnose" (resource has a live problem) or a quiet "ask AI"?
// Derived from the same status the detail badge shows, so the button matches what
// the user sees. We key off the StatusBadge `level` (the workload/pod status fns
// return it) — NOT the color string, which varies by helper. 'unknown' for kinds
// without a level (we don't assert "Diagnose" when we can't tell → quiet variant).
export type DiagnoseHealthHint = 'problem' | 'healthy' | 'unknown'
export function diagnoseHealthHint(kind: string, data: any, sveltos?: SveltosResourceFacts): DiagnoseHealthHint {
  const st = getResourceStatus(kind, data, sveltos) as { level?: string } | null
  switch (st?.level) {
    case 'unhealthy':
    case 'degraded':
    case 'alert':
      return 'problem'
    case 'healthy':
      return 'healthy'
    default:
      return 'unknown'
  }
}

export function getResourceStatus(kind: string, data: any, sveltos?: SveltosResourceFacts): { text: string; color: string; level?: string } | null {
  if (!data) return null
  const k = kind.toLowerCase()
  if (k === 'sveltosclusters' && isApiGroup(data.apiVersion, SVELTOS_CLUSTER_GROUP)) {
    const cluster = sveltos?.cluster
    if (!cluster) return null
    const conn = sveltosClusterConnectionStatus(cluster)
    if (!conn.known) return null
    return {
      text: conn.label,
      color: SEVERITY_BADGE[conn.severity],
      level: conn.level,
    }
  }
  if (k === 'clustersummaries' && isApiGroup(data.apiVersion, SVELTOS_CONFIG_GROUP)) {
    const summary = sveltos?.summary
    if (!summary?.state) return null
    const tone = SVELTOS_STATE_TONE[summary.state]
    return {
      text: SVELTOS_STATE_LABEL[summary.state],
      color: SEVERITY_BADGE[tone.badge],
      level: tone.dot,
    }
  }
  if (isSveltosProfileKind(k, apiVersionToGroup(data.apiVersion))) {
    const profile = sveltos?.profile
    if (profile?.reconciliationLabel) {
      return {
        text: profile.reconciliationLabel,
        color: SEVERITY_BADGE.neutral,
        level: 'unknown',
      }
    }
    if (profile?.syncMode === 'DryRun') {
      return { text: 'Dry run', color: SEVERITY_BADGE.neutral, level: 'unknown' }
    }
    return null
  }
  if (k === 'clusterreports' && isApiGroup(data.apiVersion, SVELTOS_CONFIG_GROUP)) {
    const plan = sveltos?.report?.plan
    if (!plan?.previewState) return null
    switch (plan.previewState) {
      case 'error':
        return { text: 'Error', color: SEVERITY_BADGE.error, level: 'unhealthy' }
      case 'would_conflict':
        return { text: 'Would conflict', color: SEVERITY_BADGE.warning, level: 'degraded' }
      case 'changes': {
        const ac = plan.actionCounts
        const changeCount = (ac?.create ?? 0) + (ac?.update ?? 0) + (ac?.delete ?? 0)
        return {
          text: changeCount > 0 ? `${changeCount} ${changeCount === 1 ? 'change' : 'changes'}` : 'Changes',
          color: SEVERITY_BADGE.info,
          level: 'neutral',
        }
      }
      case 'other': {
        const otherCount = plan.actionCounts?.other ?? 0
        return {
          text: otherCount > 0
            ? `${otherCount} ${otherCount === 1 ? 'unrecognized action' : 'unrecognized actions'}`
            : 'Unrecognized action',
          color: SEVERITY_BADGE.warning,
          level: 'unknown',
        }
      }
      case 'clean':
        return { text: 'No changes', color: SEVERITY_BADGE.neutral, level: 'unknown' }
    }
  }
  if ((k === 'clustersets' || k === 'sets') && isApiGroup(data.apiVersion, SVELTOS_CLUSTER_GROUP)) {
    return getSveltosClusterSetStatus(data)
  }
  if (
    (k === 'clusterconfigurations' && isApiGroup(data.apiVersion, SVELTOS_CONFIG_GROUP)) ||
    (k === 'classifiers' && isApiGroup(data.apiVersion, SVELTOS_CLUSTER_GROUP))
  ) {
    return null
  }
  if (k === 'customresourcedefinitions' && isApiGroup(data.apiVersion, 'apiextensions.k8s.io')) {
    const status = getCRDStatus(data)
    const badge = { text: status.text, color: HEALTH_BADGE_COLORS[status.tone], level: status.tone }
    return badge
  }
  if (k === 'kafkaconnectors' && isApiGroup(data.apiVersion, 'kafka.strimzi.io')) return getStrimziConnectorStatus(data)
  if ((k === 'kafkas' && isStrimziKafka(data)) || (k === 'kafkanodepools' && isStrimziKafkaNodePool(data))) return getStrimziClusterStatus(data)
  if ((k === 'volumesnapshots' && isVolumeSnapshot(data)) || (k === 'volumesnapshotcontents' && isVolumeSnapshotContent(data))) return getVolumeSnapshotStatus(data)
  if (k === 'volumeattachments' && isVolumeAttachment(data)) return getVolumeAttachmentStatus(data)
  // Native mutating admission policies and bindings expose only their declared configuration.
  if ((k === 'mutatingadmissionpolicies' || k === 'mutatingadmissionpolicybindings') && isApiGroup(data.apiVersion, 'admissionregistration.k8s.io')) return null
  // A class is configuration with no status of its own.
  if (k === 'volumesnapshotclasses' && isVolumeSnapshotClass(data)) return null
  if (k === 'ipaddresspools' && isMetalLBIPAddressPool(data)) return getMetalLBPoolStatus(data)
  if (k === 'configurationstates' && isMetalLBConfigurationState(data)) return getMetalLBConfigurationStateStatus(data)
  // Advertisements and peers are configuration; MetalLB writes no status on them.
  if ((k === 'l2advertisements' && isMetalLBL2Advertisement(data)) || (k === 'bgpadvertisements' && isMetalLBBGPAdvertisement(data)) || (k === 'bgppeers' && isMetalLBBGPPeer(data))) return null

  if (isApiGroup(data.apiVersion, 'opentelemetry.io')) {
    if (k === 'opentelemetrycollectors') return getOpenTelemetryCollectorStatus(data)
    if (k === 'instrumentations') return getOpenTelemetryInstrumentationStatus(data)
  }
  if (k === 'canaries' && isApiGroup(data.apiVersion, 'flagger.app')) return getFlaggerCanaryStatus(data)
  if (k === 'helmcharts' && isApiGroup(data.apiVersion, K3S_HELM_GROUP)) return getK3sHelmChartStatus(data)
  if (k === 'plans' && isApiGroup(data.apiVersion, UPGRADE_PLAN_GROUP)) return getUpgradePlanStatus(data)
  // A SecretProviderClass is configuration with no status of its own; mount
  // state belongs to each Pod and is shown in the Pod drawer.
  if (k === 'secretproviderclasses' && isApiGroup(data.apiVersion, SECRETS_STORE_GROUP)) return null
  if (k === 'pods') return getPodStatus(data)
  if (['deployments', 'statefulsets', 'daemonsets', 'rollouts'].includes(k)) {
    return getWorkloadDisplayStatus(data, k).status
  }
  if (k === 'replicasets') return getWorkloadStatus(data, k)
  if (k === 'services') {
    if (isApiGroup(data.apiVersion, 'serving.knative.dev')) {
      const status = getKnativeConditionStatus(data)
      return { text: status.text, color: status.color }
    }
    if (data.apiVersion === 'v1') return getServiceStatus(data)
  }
  if (k === 'endpointslices') {
    const endpoints = data.endpoints || []
    const ready = endpoints.filter((endpoint: any) => endpoint?.conditions?.ready !== false).length
    const text = endpoints.length === 0 ? 'No endpoints' : `${ready}/${endpoints.length} ready`
    const color = endpoints.length === 0 ? SEVERITY_BADGE.neutral :
      ready === endpoints.length ? SEVERITY_BADGE.success :
      ready > 0 ? SEVERITY_BADGE.warning :
      SEVERITY_BADGE.error
    return { text, color }
  }
  if (k === 'jobs') {
    if (data?.apiVersion?.startsWith('batch.volcano.sh/')) return getVolcanoJobStatus(data)
    if (!data?.apiVersion || data.apiVersion.startsWith('batch/')) return getJobStatus(data)
  }
  if (k === 'queues') {
    if (data?.apiVersion?.startsWith('scheduling.run.ai/')) return getKaiQueueStatus(data)
    if (data?.apiVersion?.startsWith('scheduling.volcano.sh/')) return getVolcanoQueueStatus(data)
  }
  if (k === 'podgroups') {
    if (data?.apiVersion?.startsWith('scheduling.run.ai/')) return getKaiPodGroupStatus(data)
    if (data?.apiVersion?.startsWith('scheduling.volcano.sh/')) return getVolcanoPodGroupStatus(data)
  }
  if (k === 'workspaces' && data?.apiVersion?.startsWith('kaito.sh/')) return getKaitoWorkspaceStatus(data)
  if (k === 'workerpools' && isSubstrateResource(data)) return getWorkerPoolStatus(data)
  if (k === 'sandboxes' && isAgentSandboxResource(data)) return getSandboxStatus(data)
  if (k === 'sandboxclaims' && isAgentSandboxExtensionResource(data)) return getSandboxClaimStatus(data)
  if (k === 'sandboxwarmpools' && isAgentSandboxExtensionResource(data)) return getSandboxWarmPoolStatus(data)
  if (k === 'agents' && isKagentAgent(data)) return getKagentStatus(data)
  if (k === 'workloads' && data?.apiVersion?.startsWith('kueue.x-k8s.io/')) return getKueueWorkloadStatus(data)
  if (k === 'clusterqueues' && data?.apiVersion?.startsWith('kueue.x-k8s.io/')) return getClusterQueueStatus(data)
  if (k === 'localqueues' && data?.apiVersion?.startsWith('kueue.x-k8s.io/')) return getLocalQueueStatus(data)
  if (k === 'resourceflavors' && data?.apiVersion?.startsWith('kueue.x-k8s.io/')) return getResourceFlavorStatus(data)
  if (k === 'admissionchecks' && isKueueQueueResource(data)) return getAdmissionCheckStatus(data)
  if (k === 'provisioningrequests' && ['autoscaling.x-k8s.io/v1', 'autoscaling.x-k8s.io/v1beta1'].includes(data?.apiVersion)) return getProvisioningRequestStatus(data)
  if (k === 'rayclusters' && data?.apiVersion === 'ray.io/v1') return getRayClusterStatus(data)
  if (k === 'rayjobs' && data?.apiVersion === 'ray.io/v1') return getRayJobStatus(data)
  if (k === 'rayservices' && data?.apiVersion === 'ray.io/v1') return getRayServiceStatus(data)
  if (k === 'raycronjobs' && data?.apiVersion?.startsWith('ray.io/')) return getRayCronJobStatus(data)
  if (k === 'leaderworkersets' && data?.apiVersion?.startsWith('leaderworkerset.x-k8s.io/')) return getLeaderWorkerSetStatus(data)
  if (k === 'jobsets' && isJobSetV1Alpha2(data)) return getJobSetStatus(data)
  if (k === 'inferenceservices' && data?.apiVersion?.startsWith('serving.kserve.io/')) return getInferenceServiceStatus(data)
  if ((k === 'servingruntimes' || k === 'clusterservingruntimes') && data?.apiVersion?.startsWith('serving.kserve.io/')) return getServingRuntimeStatus(data)
  if (k === 'inferencegraphs' && data?.apiVersion?.startsWith('serving.kserve.io/')) return getInferenceGraphStatus(data)
  if (k === 'trainedmodels' && data?.apiVersion?.startsWith('serving.kserve.io/')) return getTrainedModelStatus(data)
  if (k === 'llminferenceservices' && data?.apiVersion?.startsWith('serving.kserve.io/')) return getLLMInferenceServiceStatus(data)
  if (k === 'inferencepools' && (
    data?.apiVersion?.startsWith('inference.networking.k8s.io/')
    || data?.apiVersion?.startsWith('inference.networking.x-k8s.io/')
  )) return getInferencePoolStatus(data)
  if (k === 'inferenceobjectives' && (
    data?.apiVersion?.startsWith('inference.networking.x-k8s.io/')
    || data?.apiVersion?.startsWith('llm-d.ai/')
  )) return getInferenceObjectiveStatus(data)
  if (k === 'jobflows' && data?.apiVersion?.startsWith('flow.volcano.sh/')) return getJobFlowStatus(data)
  if (k === 'jobtemplates' && data?.apiVersion?.startsWith('flow.volcano.sh/')) return getJobTemplateStatus(data)
  if (k === 'ragengines' && data?.apiVersion?.startsWith('kaito.sh/')) return getRAGEngineStatus(data)
  if (k === 'nimservices' && data?.apiVersion?.startsWith('apps.nvidia.com/')) return getNIMServiceStatus(data)
  if (k === 'agentgatewaybackends' && isAgentgatewayResource(data)) return getAgentgatewayBackendStatus(data)
  if (k === 'agentgatewaypolicies' && isAgentgatewayResource(data)) return getAgentgatewayPolicyStatus(data)
  if (k === 'dynamographdeployments' && isDynamoGraphDeployment(data)) return getDynamoGraphDeploymentStatus(data)
  if (k === 'dynamocomponentdeployments' && isDynamoComponentDeployment(data)) return getDynamoComponentDeploymentStatus(data)
  if (k === 'models' && isKubeAIModel(data)) return getKubeAIModelStatus(data)
  if (k === 'nimcaches' && data?.apiVersion?.startsWith('apps.nvidia.com/')) return getNIMCacheStatus(data)
  if (k === 'nimpipelines' && data?.apiVersion?.startsWith('apps.nvidia.com/')) return getNIMPipelineStatus(data)
  if (k === 'deviceconfigs' && data?.apiVersion?.startsWith('amd.com/')) return getAMDDeviceConfigStatus(data)
  if (k === 'pytorchjobs' && data?.apiVersion?.startsWith('kubeflow.org/')) return getPyTorchJobStatus(data)
  if (k === 'tfjobs' && data?.apiVersion?.startsWith('kubeflow.org/')) return getTFJobStatus(data)
  if (k === 'mpijobs' && data?.apiVersion?.startsWith('kubeflow.org/')) return getMPIJobStatus(data)
  if (k === 'trainjobs' && data?.apiVersion?.startsWith('trainer.kubeflow.org/')) return getTrainJobStatus(data)
  if (k === 'cronjobs') return getCronJobStatus(data)
  if (k === 'hpas' || k === 'horizontalpodautoscalers') return getHPAStatus(data)
  if (k === 'nodes' && isCoreNode(data)) return getNodeStatus(data)
  if (k === 'volumes' && isApiGroup(data?.apiVersion, LONGHORN_GROUP)) return getLonghornVolumeStatus(data)
  if (k === 'persistentvolumeclaims') return getPVCStatus(data)
  if (k === 'analysisruns') return getAnalysisRunStatus(data)
  // Same collision guard as the render branch above — Katib's unrelated
  // Experiment CRD (kubeflow.org) shares this plural and doesn't report the
  // AnalysisPhase vocabulary getAnalysisRunStatus expects.
  if (k === 'experiments' && isApiGroup(data?.apiVersion, 'argoproj.io')) return getAnalysisRunStatus(data)
  if (k === 'workflows') return getWorkflowStatus(data)
  if (k === 'cronworkflows') return getCronWorkflowStatus(data)
  if (k === 'certificates') {
    if (isApiGroup(data.apiVersion, 'networking.internal.knative.dev')) {
      const status = getKnativeConditionStatus(data)
      return { text: status.text, color: status.color }
    }
    if (isApiGroup(data.apiVersion, 'cert-manager.io')) return getCertificateStatus(data)
  }
  if (k === 'persistentvolumes') return getPVStatus(data)
  if (k === 'certificaterequests') return getCertificateRequestStatus(data)
  if (k === 'certificatesigningrequests' && isCertificateSigningRequest(data)) return getCertificateSigningRequestStatus(data)
  if (k === 'clusterissuers') return getClusterIssuerStatus(data)
  if (k === 'issuers') return getIssuerStatus(data)
  if (k === 'orders') return getOrderState(data)
  if (k === 'challenges') return getChallengeState(data)
  if (k === 'gateways') {
    if (isApiGroup(data.apiVersion, 'networking.istio.io')) return getIstioGatewayStatus(data)
    if (isApiGroup(data.apiVersion, 'gateway.networking.k8s.io')) return getGatewayStatus(data)
  }
  if (k === 'gatewayclasses') return getGatewayClassStatus(data)
  if ((k === 'httproutes' || k === 'grpcroutes') && isApiGroup(data.apiVersion, 'gateway.networking.k8s.io')) return getRouteStatus(data)
  if (isApiGroup(data.apiVersion, 'gateway.networking.k8s.io')) {
    if (k === 'listenersets') return getListenerSetStatus(data)
    if (k === 'backendtlspolicies') return getBackendTLSPolicyStatus(data)
    // A ReferenceGrant is permission configuration with no status of its own.
    if (k === 'referencegrants') return null
  }
  if (k === 'tcproutes' || k === 'tlsroutes' || k === 'udproutes') return getRouteStatus(data)
  if (k === 'sealedsecrets') return getSealedSecretStatus(data)
  if (k === 'poddisruptionbudgets') return getPDBStatus(data)
  const isFluxResource = getGitOpsTool(k, apiVersionToGroup(data.apiVersion)) === 'flux'
  if (k === 'gitrepositories' && isFluxResource) return getGitRepositoryStatus(data)
  if (k === 'externalartifacts' && isApiGroup(data.apiVersion, 'source.toolkit.fluxcd.io')) return getExternalArtifactStatus(data)
  if (k === 'artifactgenerators' && isApiGroup(data.apiVersion, 'source.extensions.fluxcd.io')) return getArtifactGeneratorStatus(data)
  if (FLUX_OPERATOR_PLURALS.includes(k) && isApiGroup(data.apiVersion, FLUX_OPERATOR_GROUP)) return getFluxOperatorStatus(data)
  if (k === 'ocirepositories' && isFluxResource) return getOCIRepositoryStatus(data)
  if (k === 'helmrepositories' && isFluxResource) return getHelmRepositoryStatus(data)
  if (k === 'kustomizations' && isFluxResource) return getKustomizationStatus(data)
  if (k === 'helmreleases' && isFluxResource) return getFluxHelmReleaseStatus(data)
  if (k === 'alerts' && isFluxResource) return getFluxAlertStatus(data)
  if (k === 'applications' && isApiGroup(data.apiVersion, 'argoproj.io')) return getArgoApplicationStatus(data)
  if (k === 'nodepools') return getNodePoolStatus(data)
  if (k === 'nodeclaims') return getNodeClaimStatus(data)
  if (k === 'ec2nodeclasses') return getEC2NodeClassStatus(data)
  if (k === 'scaledobjects') return getScaledObjectStatus(data)
  if (k === 'scaledjobs') return getScaledJobStatus(data)
  if (k === 'servicemonitors') return getServiceMonitorStatus(data)
  if (k === 'prometheusrules') return getPrometheusRuleStatus(data)
  if (k === 'podmonitors') return getPodMonitorStatus(data)
  if (k === 'vulnerabilityreports') return getVulnerabilityReportStatus(data)
  if (k === 'configauditreports') return getConfigAuditReportStatus(data)
  if (k === 'exposedsecretreports') return getExposedSecretReportStatus(data)
  if (k === 'rbacassessmentreports' || k === 'clusterrbacassessmentreports' || k === 'infraassessmentreports' || k === 'clusterinfraassessmentreports') return getRbacAssessmentReportStatus(data)
  if (k === 'clustercompliancereports') return getClusterComplianceReportStatus(data)
  if (k === 'sbomreports' || k === 'clustersbomreports') return getSbomReportStatus(data)
  if (k === 'policyreports' || k === 'clusterpolicyreports') return getPolicyReportStatus(data)
  if (k === 'kyvernopolicies' || k === 'clusterpolicies'
    || (k === 'policies' && isApiGroup(data.apiVersion, 'kyverno.io'))) {
    if (data?.apiVersion?.startsWith('nvidia.com/')) return getNvidiaClusterPolicyStatus(data)
    return getKyvernoPolicyStatus(data)
  }
  // Modern CEL family — group-gated so a foreign CRD sharing one of these
  // generic plurals falls through to the default status rather than being
  // described in Kyverno's vocabulary.
  if (KYVERNO_MODERN_PLURALS.has(k) && isModernKyvernoPolicy(data)) return getModernKyvernoPolicyStatus(data)
  if (k === 'policyexceptions' && isAnyKyvernoPolicyException(data)) return getKyvernoPolicyExceptionStatus(data)
  if ((k === 'cleanuppolicies' || k === 'clustercleanuppolicies') && data?.apiVersion?.startsWith('kyverno.io/')) {
    return getKyvernoCleanupPolicyStatus(data)
  }
  if (k === 'nvidiadrivers') return getNvidiaDriverStatus(data)
  if (k === 'resourceclaims') return getResourceClaimStatus(data)
  if (k === 'resourceclaimtemplates') return getResourceClaimTemplateStatus(data)
  if (k === 'deviceclasses') return getDeviceClassStatus(data)
  if (k === 'resourceslices') return getResourceSliceStatus(data)
  // Positive guards both ways. A third `backups` CRD matches neither and falls
  // through to the generic phase/conditions handling at the end of this
  // function, rather than borrowing whichever engine used to be the fallback.
  if (k === 'backups') {
    if (isApiGroup(data.apiVersion, CNPG_GROUP)) return getCNPGBackupStatus(data)
    if (isApiGroup(data.apiVersion, 'velero.io')) return getBackupStatus(data)
  }
  // Group-guarded: `objectstores` is a generic plural another operator could
  // claim, and a foreign CR must not borrow CNPG's recovery-window semantics.
  if (k === 'objectstores' && isApiGroup(data.apiVersion, 'barmancloud.cnpg.io')) {
    return getCNPGObjectStoreStatus(data)
  }
  // Group-guarded for the same reason as the renderers: these plurals are
  // generic enough that another operator can serve them.
  if ((k === 'databases' || k === 'publications' || k === 'subscriptions' || k === 'databaseroles') && isApiGroup(data.apiVersion, CNPG_GROUP)) {
    return getCNPGDeclarativeStatus(data)
  }
  if (k === 'globalcontextentries') return getKyvernoGlobalContextStatus(data)
  if (k === 'updaterequests') return getKyvernoRequestState(data)
  if (k === 'ephemeralreports' || k === 'clusterephemeralreports') return getKyvernoReportStatus(data)
  if (k === 'restores' && isVeleroResource(data)) return getRestoreStatus(data)
  if (k === 'schedules' && isVeleroResource(data)) return getScheduleStatus(data)
  if (k === 'backupstoragelocations' && isVeleroResource(data)) return getBSLStatus(data)
  // Repositories have table columns and raise their own issue, but had no branch
  // here — so the drawer header fell through to the raw phase and showed
  // "NotReady" beside a table cell reading "Not ready". Same object, two
  // spellings. Deliberately NOT added to KNOWN_KINDS: there is no detail
  // renderer for this kind, and listing it there suppresses GenericRenderer.
  if (k === 'backuprepositories' && isVeleroResource(data)) return getBackupRepositoryStatus(data)
  if (k === 'externalsecrets') return getExternalSecretStatus(data)
  if (k === 'pushsecrets' && isApiGroup(data?.apiVersion, 'external-secrets.io')) return getPushSecretStatus(data)
  if (k === 'clusterexternalsecrets') return getClusterExternalSecretStatus(data)
  if (k === 'secretstores') return getSecretStoreStatus(data)
  if (k === 'clustersecretstores') return getClusterSecretStoreStatus(data)
  if (k === 'clusters') {
    if (isApiGroup(data.apiVersion, 'cluster.x-k8s.io')) return getCAPIClusterStatus(data)
    if (isApiGroup(data.apiVersion, CNPG_GROUP)) return getCNPGClusterStatus(data)
    // Third-party `clusters` CRDs (KubeBlocks, Redis/Valkey) fall through to the
    // generic handling below instead of getting a fabricated PostgreSQL status.
  }
  if (k === 'machines' && isApiGroup(data.apiVersion, 'cluster.x-k8s.io')) return getMachineStatus(data)
  if (k === 'machinedeployments') return getMachineDeploymentStatus(data)
  if (k === 'machinesets' && isApiGroup(data.apiVersion, 'cluster.x-k8s.io')) return getMachineSetStatus(data)
  if (k === 'machinepools') return getMachinePoolStatus(data)
  if (k === 'kubeadmcontrolplanes') return getKCPStatus(data)
  if (k === 'clusterclasses') return getClusterClassStatus(data)
  if (k === 'machinehealthchecks') return getMachineHealthCheckStatus(data)
  // AWS CAPI Infrastructure Provider
  if (k === 'awsmanagedcontrolplanes') return getAWSMCPStatus(data)
  if (k === 'awsmanagedmachinepools') return getAWSMMPStatus(data)
  if (k === 'awsmachines') return getAWSMachineStatus(data)
  if (k === 'awsmanagedclusters') return getAWSManagedClusterStatus(data)
  // GCP CAPI Infrastructure Provider
  if (k === 'gcpmanagedcontrolplanes') return getGCPMCPStatus(data)
  if (k === 'gcpmanagedmachinepools') return getGCPMMPStatus(data)
  if (k === 'gcpmachines') return getGCPMachineStatus(data)
  if (k === 'gcpmanagedclusters') return getGCPManagedClusterStatus(data)
  // Azure CAPI Infrastructure Provider
  if (k === 'azuremanagedcontrolplanes') return getAzureMCPStatus(data)
  if (k === 'azuremanagedmachinepools') return getAzureMMPStatus(data)
  if (k === 'azuremachines') return getAzureMachineStatus(data)
  if (k === 'azuremanagedclusters') return getAzureManagedClusterStatus(data)
  if (k === 'scheduledbackups' && isApiGroup(data.apiVersion, CNPG_GROUP)) return getCNPGScheduledBackupStatus(data)
  if (k === 'poolers' && isApiGroup(data.apiVersion, CNPG_GROUP)) return getCNPGPoolerStatus(data)
  if (k === 'virtualservices') return getVirtualServiceStatus(data)
  if (k === 'destinationrules') return getDestinationRuleStatus(data)
  if (k === 'serviceentries') return getServiceEntryStatus(data)
  if (k === 'peerauthentications') return getPeerAuthenticationStatus(data)
  if (k === 'authorizationpolicies') return getAuthorizationPolicyStatus(data)

  // Crossplane — Provider/Function/Configuration share package conditions;
  // ProviderConfig has its own; MR/XR/Claim detected by spec shape.
  if ((k === 'providers' || k === 'functions' || k === 'configurations') && data?.apiVersion?.startsWith('pkg.crossplane.io/')) {
    return getProviderStatus(data)
  }
  if (k === 'providerconfigs') return getProviderConfigStatus(data)
  if (isManagedResource(data) || isComposite(data) || isClaim(data)) {
    return getCrossplaneStatus(data)
  }

  // Contour HTTPProxy
  if (k === 'httpproxies') {
    const s = getHTTPProxyStatus(data)
    if (s.status === 'healthy') return { text: s.label, color: SEVERITY_BADGE.success }
    if (s.status === 'unhealthy') return { text: s.label, color: SEVERITY_BADGE.error }
    if (s.status === 'degraded') return { text: s.label, color: SEVERITY_BADGE.warning }
    return null
  }

  // Knative Revisions have custom status logic (scaled-to-zero, activating)
  if (k === 'knativerevisions') {
    const status = getRevisionStatus(data)
    return { text: status.text, color: status.color }
  }

  // All other Knative resources use the standard Ready condition pattern
  const knativeConditionKinds = [
    'knativeservices', 'knativeconfigurations', 'knativeroutes',
    'brokers', 'triggers',
    'pingsources', 'apiserversources', 'containersources', 'sinkbindings',
    'channels', 'inmemorychannels',
    'sequences', 'parallels',
    'domainmappings', 'knativeingresses', 'knativecertificates', 'serverlessservices',
  ]
  // `subscriptions` is shared with CNPG (handled above) and with any number of
  // other operators, so it is matched by group rather than by name — reading a
  // foreign CRD's conditions as Knative's is the status half of the same
  // collision the renderers guard.
  const isKnativeSubscription = k === 'subscriptions' && isApiGroup(data.apiVersion, 'messaging.knative.dev')
  if (
    knativeConditionKinds.includes(k)
    || isKnativeSubscription
    || (k === 'ingresses' && isApiGroup(data.apiVersion, 'networking.internal.knative.dev'))
  ) {
    const status = getKnativeConditionStatus(data)
    return { text: status.text, color: status.color }
  }

  if (getCrossplanePauseState(data) === 'acknowledged') return getCrossplaneStatus(data)

  const derived = getGenericResourceStatus(data)
  if (derived) return { text: derived.text, color: HEALTH_BADGE_COLORS[derived.tone] }

  return null
}
