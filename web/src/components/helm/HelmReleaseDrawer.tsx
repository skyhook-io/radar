import { AlertBanner } from '@skyhook-io/k8s-ui/components/ui/drawer-components'
import { useState, useCallback, useEffect, useRef } from 'react'
import { flushSync } from 'react-dom'
import { FetchResult, compareVersions, objectActionClass, usePhoneLayout } from '@skyhook-io/k8s-ui'
import { startViewTransitionSafe } from '@skyhook-io/k8s-ui/utils/view-transition'
import { useRefreshAnimation } from '../../hooks/useRefreshAnimation'
import { X, Copy, Check, RefreshCw, Package, Code, History, Settings, Link2, Anchor, GitFork, BookOpen, ArrowUpCircle, Trash2, GitBranch, AlertTriangle, RotateCcw, Clock, GitCompare, ExternalLink, SlidersHorizontal, Eye, Loader2, Server } from 'lucide-react'
import yaml from 'yaml'
import { useWorkspaceNavigate } from '../workspace/useWorkspaceNavigate'
import { clsx } from 'clsx'
import { useHelmRelease, useHelmManifest, useHelmValues, useHelmUpgradeInfo, useHelmReleaseVersions, useHelmUninstall, upgradeWithProgress, rollbackWithProgress, useHelmPreviewValues, useHelmSourceVersions, useRadarFeature, HelmSourceSelectionError, isHelmReleaseReadDenied, isHelmReleaseNotCollected } from '../../api/client'
import { ValuesDiffPreview } from './ValuesDiffPreview'
import { useQueryClient } from '@tanstack/react-query'
import { ConfirmDialog } from '../ui/ConfirmDialog'
import { Tooltip } from '../ui/Tooltip'
import { Markdown } from '../ui/Markdown'
import { HelmReleaseNotes } from './HelmReleaseNotes'
import type { SelectedHelmRelease, HelmHook, ChartDependency, HelmOperation, HelmOperationInsight, HelmOwnedResource, HookDiagnostic, HookLogEvidence, UpgradeInfo, ValuesPreviewResponse, SourceUpgradeSelection } from '../../types'
import { apiVersionToGroup, kindToPluralWithGroup, type NavigateToResource } from '../../utils/navigation'
import { formatDate } from './helm-utils'
import { getHelmStatusColor, getKindBadgeColor, getResourceStatusColor, SEVERITY_BADGE, SEVERITY_TEXT } from '../../utils/badge-colors'
import { useCanHelmAct } from '../../api/client'
import { RevisionHistory } from './RevisionHistory'
import { ManifestViewer } from './ManifestViewer'
import { ValuesViewer } from './ValuesViewer'
import { OwnedResources } from './OwnedResources'
import { TrackChartSourceDialog } from './TrackChartSourceDialog'
import { HelmDrawerFrame } from './HelmDrawerFrame'
import { ObservedHelmReleaseDrawer } from './ObservedHelmReleaseDrawer'
import { canHaveRemoteManager, RemoteManagerLinks, remoteUpgradeHint, reconciles, releaseManagers, useRemoteManagers } from '../gitops/RemoteManagers'
import { HIDDEN_K3S_TEXT, ReleaseControllerNote, controllerManagedText, otherController as otherControllerOf } from './releaseController'
import type { HelmReleaseController } from '@skyhook-io/k8s-ui'
import { Collapse, CollapseChevron } from '@skyhook-io/k8s-ui/components/ui/Collapse'
import { Disclosure } from '@skyhook-io/k8s-ui/components/ui/Disclosure'

interface HelmReleaseDrawerProps {
  release: SelectedHelmRelease
  onClose: () => void
  onNavigateToResource?: NavigateToResource
  /** Controls slide-in/out animation (driven by useAnimatedUnmount) */
  isOpen?: boolean
  /** Closed and sliding out (from useAnimatedUnmount): takes no more input, and gives focus back */
  isLeaving?: boolean
  /** Right inset in px so the drawer sits beside a docked side panel (AI), not under it. */
  rightInset?: number
  /** Top offset in px. Defaults to Radar's own header; 0 where a host app hides it. */
  headerHeight?: number
}

export function effectiveHelmStorageNamespace(release: SelectedHelmRelease): string {
  return release.storageNamespace || release.namespace
}

type TabId = 'overview' | 'history' | 'manifest' | 'values' | 'resources' | 'hooks'

interface UpgradePreviewRequest {
 sourceUpgrade?: SourceUpgradeSelection
 sourceYaml?: string
  targetVersion: string
  values: Record<string, unknown>
  repositoryName?: string
}

interface ParsedUpgradeValues {
  values: Record<string, unknown> | null
  error: string | null
}

type UpgradeSourceIssue = NonNullable<UpgradeInfo['sourceIssue']>
type ActionableUpgradeSourceIssue = Exclude<UpgradeSourceIssue, 'release_changing'>

function getUpgradeSourceIssue(upgradeInfo: UpgradeInfo): UpgradeSourceIssue | undefined {
  return upgradeInfo.sourceIssue
}

// Someone who can't choose the source gets the fact, not the instruction.
export function getUpgradeSourceIssueLabel(issue: UpgradeSourceIssue, canChoose: boolean) {
  switch (issue) {
    case 'release_changing': return 'Helm operation in progress'
    case 'source_confirmation_required': return canChoose ? 'confirm chart source' : 'chart source not confirmed'
    case 'repo_index_error': return 'chart repo index failed'
    case 'source_unavailable': return 'chart source unavailable'
    case 'source_change_required': return canChoose ? 'choose chart source' : 'chart source change failed'
    case 'ambiguous_repository':
    case 'ambiguous_source':
    case 'untracked':
      return canChoose ? 'choose chart source' : 'chart source unknown'
  }
}

const SOURCE_UNAVAILABLE = 'The recorded source is not configured or cannot verify the installed chart version on this Radar installation.'

export function getUpgradeSourceIssueTooltip(issue: UpgradeSourceIssue, canChoose: boolean, disabledReason: string | undefined) {
  if (issue === 'release_changing') return 'Wait for the current Helm operation to finish.'
  if (!canChoose) {
    const fact = issue === 'repo_index_error' ? 'A configured Helm repo index failed, so Radar can’t look for updates.'
      : issue === 'source_unavailable' ? SOURCE_UNAVAILABLE
      : issue === 'source_change_required' ? 'The previous chart change failed, so Radar can’t look for updates until someone selects a source.'
      : 'Radar can’t look for updates until this release’s chart source is settled.'
    return [fact, disabledReason].filter(Boolean).join(' ')
  }
  switch (issue) {
    case 'source_confirmation_required': return 'Verify the recorded source, or select a source for the next upgrade.'
    case 'source_change_required': return 'The previous chart change failed. Select a source and preview again.'
    case 'repo_index_error':
      return 'A configured Helm repo index failed. Fix or refresh that repo, or register an OCI prefix if this chart came from OCI.'
    case 'ambiguous_repository':
      return 'More than one configured repository has this chart. Choose the one it came from so Radar can look for updates.'
    case 'ambiguous_source':
      return 'More than one configured source matches this chart. Choose the one it came from so Radar can look for updates.'
    case 'source_unavailable':
      return SOURCE_UNAVAILABLE
    case 'untracked':
      return 'Helm doesn’t record which repository a chart came from. Choose the source so Radar can look for updates.'
  }
}

function parseUpgradeValuesYaml(raw: string): ParsedUpgradeValues {
  try {
    const parsed = yaml.parse(raw)
    if (parsed === null || parsed === undefined) return { values: {}, error: null }
    if (typeof parsed !== 'object' || Array.isArray(parsed)) {
      return { values: null, error: 'Values must be a YAML mapping (key: value), not a list or single value' }
    }
    return { values: parsed as Record<string, unknown>, error: null }
  } catch (err) {
    return { values: null, error: err instanceof Error ? err.message : 'Invalid YAML' }
  }
}

export function isUpgradeSourceIssueActionable(issue: UpgradeInfo['sourceIssue']): issue is ActionableUpgradeSourceIssue {
  return Boolean(issue && issue !== 'release_changing')
}

export interface UpgradePickerVersion {
  version: string
  // False for the installed version once the repository no longer publishes it:
  // it is shown for orientation but can't be picked.
  selectable: boolean
}

// Versions for the upgrade picker, newest first as the server returns them.
// When the repository dropped the installed version, it is slotted in by
// version order as a non-selectable entry so the user still sees where they are.
// Returns null when there is nothing to choose between.
export function upgradePickerVersions(available: string[] | undefined, current: string | undefined): UpgradePickerVersion[] | null {
  if (!available) return null
  const entries: UpgradePickerVersion[] = available.map(version => ({ version, selectable: true }))
  if (current && !available.includes(current)) {
    const olderIndex = available.findIndex(v => compareVersions(v, current) === -1)
    entries.splice(olderIndex === -1 ? entries.length : olderIndex, 0, { version: current, selectable: false })
  }
  return entries.length > 1 ? entries : null
}

export const DEFAULT_SHOW_EFFECTIVE_VALUES = false

export function HelmReleaseDrawer({ release, onClose, onNavigateToResource, isOpen = true, isLeaving = false, rightInset = 0, headerHeight }: HelmReleaseDrawerProps) {
  // A row built without Helm's storage says so, which spares a read that would
  // only be refused. A shared link doesn't, so it learns from the refusal:
  // the caller's own denial, or Radar not collecting Secrets at all.
  const { error } = useHelmRelease(effectiveHelmStorageNamespace(release), release.name, { enabled: !release.observed })
  const { support } = useRadarFeature('helmInventory')
  const notCollected = Boolean(release.storageNotCollected) || (support === 'supported' && isHelmReleaseNotCollected(error))
  const observed = release.observed || notCollected || (support === 'supported' && isHelmReleaseReadDenied(error))
  return (
    <HelmDrawerFrame onClose={onClose} isOpen={isOpen} isLeaving={isLeaving} rightInset={rightInset} headerHeight={headerHeight}>
      {observed ? (
        <ObservedHelmReleaseDrawer release={release} notCollected={notCollected} onClose={onClose} onNavigateToResource={onNavigateToResource} />
      ) : (
        <FullHelmRelease release={release} onClose={onClose} onNavigateToResource={onNavigateToResource} />
      )}
    </HelmDrawerFrame>
  )
}

function FullHelmRelease({ release, onClose, onNavigateToResource }: Pick<HelmReleaseDrawerProps, 'release' | 'onClose' | 'onNavigateToResource'>) {
  const navigate = useWorkspaceNavigate()
  const [activeTab, setActiveTab] = useState<TabId>('overview')
  const [copied, setCopied] = useState<string | null>(null)
  const [selectedRevision, setSelectedRevision] = useState<number | undefined>(undefined)
  const [showEffectiveValues, setShowEffectiveValues] = useState(DEFAULT_SHOW_EFFECTIVE_VALUES)
  const [rollbackRevision, setRollbackRevision] = useState<number | null>(null)
  const [showUninstallConfirm, setShowUninstallConfirm] = useState(false)
  const [showUpgradeConfirm, setShowUpgradeConfirm] = useState(false)
  const sourceFeature = useRadarFeature('helmSourceIdentity')
  const [showTrackSource, setShowTrackSource] = useState(false)
  const [selectedVersion, setSelectedVersion] = useState<string | null>(null)
  const [sourceRetryMessage, setSourceRetryMessage] = useState<string | null>(null)
  const [sourceRetryYaml, setSourceRetryYaml] = useState<string | null>(null)
  const [selectedSourceUpgrade, setSelectedSourceUpgrade] = useState<SourceUpgradeSelection | null>(null)
  const selectedSourceRef = useRef<SourceUpgradeSelection | null>(null)
  const [adjustValues, setAdjustValues] = useState(false)
  // Phones upgrade with the existing values. An adjustment already open when
  // a phone rotates to portrait stays visible, since its edits would
  // otherwise apply unseen.
  const isPhone = usePhoneLayout()
  const [editedUpgradeYaml, setEditedUpgradeYaml] = useState('')
  const [upgradeYamlError, setUpgradeYamlError] = useState<string | null>(null)
  const [upgradeValuesSeeded, setUpgradeValuesSeeded] = useState(false)
  const [upgradePreview, setUpgradePreview] = useState<ValuesPreviewResponse | null>(null)
  const [upgradePreviewRequest, setUpgradePreviewRequest] = useState<UpgradePreviewRequest | null>(null)
  const [showUpgradePreview, setShowUpgradePreview] = useState(false)
  const targetVersionRef = useRef('')
  const editedUpgradeYamlRef = useRef('')
  const helmNamespace = effectiveHelmStorageNamespace(release)
  const releaseKey = `${helmNamespace}/${release.name}`
  const activeReleaseRef = useRef(releaseKey)
  const { allowed: canHelmWrite, reason: helmActReason } = useCanHelmAct(helmNamespace)
  const canChooseSource = canHelmWrite && sourceFeature.support === 'supported'
  const chooseSourceReason = canHelmWrite && sourceFeature.support === 'unsupported' ? 'Choosing a chart source here needs a newer Radar on this cluster.' : helmActReason

  const { data: releaseDetail, isLoading, error: releaseError, refetch: refetchRelease } = useHelmRelease(
    helmNamespace,
    release.name
  )
  const { index: managerIndex, refresh } = useRemoteManagers(!!releaseDetail && canHaveRemoteManager(releaseDetail))
  const [refetch, isRefreshAnimating] = useRefreshAnimation(() => Promise.all([refetchRelease(), refresh()]))
  const managers = releaseDetail && releaseManagers(managerIndex, releaseDetail)
  const managedByProfile = managers?.some(reconciles)
  const otherController = releaseDetail ? otherControllerOf(releaseDetail) : undefined
  const hiddenK3s = !otherController && !!releaseDetail?.managedByK3s
  const managedOutsideHelm = !!otherController || hiddenK3s || !!managedByProfile

  // Fetch manifest for selected revision (or latest)
  const { data: manifest, isLoading: manifestLoading } = useHelmManifest(
    helmNamespace,
    release.name,
    selectedRevision,
  )

  // Fetch values
  const { data: values, isLoading: valuesLoading, error: valuesError, refetch: refetchValues } = useHelmValues(
    helmNamespace,
    release.name,
    true,
    true,
    selectedRevision,
  )
  const {
    data: upgradeValues,
    isLoading: upgradeValuesLoading,
    error: upgradeValuesError,
  } = useHelmValues(
    helmNamespace,
    release.name,
    false,
    showUpgradeConfirm && adjustValues,
  )

  // Lazy check for upgrade availability
  const { data: upgradeInfo, isLoading: upgradeLoading, error: upgradeError } = useHelmUpgradeInfo(
    helmNamespace,
    release.name
  )
  const upgradeErrorMessage = upgradeError instanceof Error ? upgradeError.message : 'Upgrade check failed'
  const upgradeSourceIssue = upgradeInfo ? getUpgradeSourceIssue(upgradeInfo) : undefined

  // Available versions for the upgrade dialog's picker — only fetched while the
  // confirm dialog is open. Default the selection to latest when it opens.
  const {
    data: normalVersions,
    isLoading: normalVersionsLoading,
    error: normalVersionsError,
  } = useHelmReleaseVersions(helmNamespace, release.name, showUpgradeConfirm && !selectedSourceUpgrade)
  const sourceVersions = useHelmSourceVersions(helmNamespace, release.name, selectedSourceUpgrade, showUpgradeConfirm)
  const availableVersions = selectedSourceUpgrade ? sourceVersions.data : normalVersions
  const availableVersionsLoading = selectedSourceUpgrade ? sourceVersions.isLoading : normalVersionsLoading
  const availableVersionsError = selectedSourceUpgrade ? sourceVersions.error : normalVersionsError
  const targetVersion = selectedVersion ?? (selectedSourceUpgrade ? sourceVersions.data?.[0] : upgradeInfo?.latestVersion) ?? ''
  const selectableVersions = upgradePickerVersions(availableVersions, upgradeInfo?.currentVersion)
  // Semver compare, not list-position: the installed version may be older than
  // the newest-N versions the picker shows, so it isn't always in the list.
  const isDowngrade = Boolean(
    targetVersion && upgradeInfo?.currentVersion &&
    compareVersions(targetVersion, upgradeInfo.currentVersion) === -1
  )

  // Mutations for actions
  const uninstallMutation = useHelmUninstall()
  const upgradePreviewMutation = useHelmPreviewValues()
  const isPreviewingUpgrade = upgradePreviewMutation.isPending
  const queryClient = useQueryClient()
  const [upgradeProgress, setUpgradeProgress] = useState<{ phase: string; message: string }[]>([])
  const [isUpgrading, setIsUpgrading] = useState(false)
  const allowUpgradeDialog = !managedByProfile || isUpgrading
  const [rollbackProgress, setRollbackProgress] = useState<{ phase: string; message: string }[]>([])
  const [isRollingBack, setIsRollingBack] = useState(false)

  useEffect(() => {
    targetVersionRef.current = targetVersion
  }, [targetVersion])

  useEffect(() => {
    activeReleaseRef.current = releaseKey
    setSourceRetryMessage(null)
    setSourceRetryYaml(null)
    selectedSourceRef.current = null
    setSelectedSourceUpgrade(null)
    setSelectedVersion(null)
    setShowUpgradeConfirm(false)
    setShowTrackSource(false)
    setAdjustValues(false)
    setUpgradeValuesSeeded(false)
    setEditedUpgradeYaml('')
    editedUpgradeYamlRef.current = ''
    setUpgradePreview(null)
    setUpgradePreviewRequest(null)
    setShowUpgradePreview(false)
    setUpgradeProgress([])
    setIsUpgrading(false)
  }, [releaseKey])

  const copyToClipboard = useCallback((text: string, key: string) => {
    navigator.clipboard.writeText(text)
    setCopied(key)
    setTimeout(() => setCopied(null), 2000)
  }, [])

  const switchTab = useCallback((tab: TabId) => {
    // Swallow the InvalidStateError the API rejects with on rapid
    // tab clicks (SKY-833 bug 49); fall back synchronously when the
    // API isn't available.
    startViewTransitionSafe(() => flushSync(() => setActiveTab(tab)))
  }, [])

  const handleCompareRevisions = useCallback((rev1: number, rev2: number) => {
    const params = new URLSearchParams()
    const globalNamespaces = new URLSearchParams(window.location.search).get('namespaces')
    if (globalNamespaces) params.set('namespaces', globalNamespaces)
    params.set('release', `${release.namespace}/${release.name}`)
    if (release.storageNamespace) params.set('releaseStorage', release.storageNamespace)
    params.set('revision1', String(rev1))
    params.set('revision2', String(rev2))
    navigate({ pathname: '/helm/compare', search: params.toString() })
  }, [navigate, release.name, release.namespace, release.storageNamespace])

  const handleViewRevision = (revision: number) => {
    setSelectedRevision(revision)
    switchTab('manifest')
  }

  const handleRollbackRequest = canHelmWrite ? setRollbackRevision : undefined
  const suggestedRevision = releaseDetail?.suggestedRollbackRevision

  const handleRollbackConfirm = async () => {
    if (rollbackRevision === null) return
    setIsRollingBack(true)
    setRollbackProgress([])

    try {
      await rollbackWithProgress(
        helmNamespace,
        release.name,
        rollbackRevision,
        (event) => {
          if (event.type === 'progress' && event.message) {
            setRollbackProgress(prev => [...prev, {
              phase: event.phase || 'progress',
              message: event.message || '',
            }])
          }
        }
      )

      setRollbackProgress(prev => [...prev, {
        phase: 'complete',
        message: `Successfully rolled back to revision ${rollbackRevision}`,
      }])

      queryClient.invalidateQueries({ queryKey: ['helm-releases'] })
      queryClient.invalidateQueries({ queryKey: ['helm-release', helmNamespace, release.name] })

      setTimeout(() => {
        setRollbackRevision(null)
        setRollbackProgress([])
        refetch()
        switchTab('resources')
      }, 1500)
    } catch (err) {
      setRollbackProgress(prev => [...prev, {
        phase: 'error',
        message: err instanceof Error ? err.message : 'Rollback failed',
      }])
    } finally {
      setIsRollingBack(false)
    }
  }

  const handleUninstallConfirm = () => {
    uninstallMutation.mutate(
      { namespace: helmNamespace, name: release.name },
      {
        onSuccess: () => {
          setShowUninstallConfirm(false)
          onClose()
        },
        onError: () => {
          // Keep dialog open on error so user can see the error state
        },
      }
    )
  }

  const resetUpgradeDialog = () => {
    setSelectedSourceUpgrade(null)
    selectedSourceRef.current = null
    setUpgradeProgress([])
    setSelectedVersion(null)
    setAdjustValues(false)
    setEditedUpgradeYaml('')
    editedUpgradeYamlRef.current = ''
    setUpgradeYamlError(null)
    setUpgradeValuesSeeded(false)
    setUpgradePreview(null)
    setUpgradePreviewRequest(null)
    setShowUpgradePreview(false)
    upgradePreviewMutation.reset()
  }

  useEffect(() => {
    if (!adjustValues || !upgradeValues || upgradeValuesSeeded) return
    const nextYaml = userSuppliedToYaml(upgradeValues.userSupplied)
    editedUpgradeYamlRef.current = nextYaml
    setEditedUpgradeYaml(nextYaml)
    setUpgradeYamlError(null)
    setUpgradeValuesSeeded(true)
  }, [adjustValues, upgradeValues, upgradeValuesSeeded])

  const handleToggleAdjustValues = () => {
    if (selectedSourceUpgrade) return
    if (adjustValues) {
      setAdjustValues(false)
      return
    }

    setEditedUpgradeYaml('')
    editedUpgradeYamlRef.current = ''
    setUpgradeYamlError(null)
    setUpgradeValuesSeeded(false)
    upgradePreviewMutation.reset()
    setAdjustValues(true)
  }

  const getEditedUpgradeValues = () => {
    if (!adjustValues) return {}
    const parsed = parseUpgradeValuesYaml(editedUpgradeYamlRef.current)
    setUpgradeYamlError(parsed.error)
    return parsed.values
  }

  const reopenSourcePicker = (message: string) => {
    queryClient.invalidateQueries({ queryKey: ['helm-source-status', helmNamespace, release.name] })
    queryClient.invalidateQueries({ queryKey: ['helm-source-versions', helmNamespace, release.name] })
    queryClient.invalidateQueries({ queryKey: ['helm-values', helmNamespace, release.name] })
    queryClient.invalidateQueries({ queryKey: ['helm-upgrade-info', helmNamespace, release.name] })
    queryClient.invalidateQueries({ queryKey: ['helm-batch-upgrade-info'] })
    setSourceRetryYaml(adjustValues ? editedUpgradeYamlRef.current : null)
    setSourceRetryMessage(message)
    selectedSourceRef.current = null
    setSelectedSourceUpgrade(null)
    setShowUpgradePreview(false)
    setShowUpgradeConfirm(false)
    setShowTrackSource(true)
  }

  const handleUpgradePreview = async () => {
    const previewReleaseKey = releaseKey
    if (!targetVersion || upgradeValuesLoading || upgradeValuesError || !upgradeValuesSeeded) return
    const editedValues = getEditedUpgradeValues()
    if (!editedValues) return
    const previewYaml = editedUpgradeYamlRef.current
    const previewRequest: UpgradePreviewRequest = {
      targetVersion,
      values: editedValues,
      repositoryName: selectedSourceUpgrade ? undefined : upgradeInfo?.repositoryName,
      sourceUpgrade: selectedSourceUpgrade ?? undefined,
      sourceYaml: previewYaml,
    }
    try {
      const result = await upgradePreviewMutation.mutateAsync({
        namespace: helmNamespace,
        name: release.name,
        values: previewRequest.values,
        version: previewRequest.targetVersion,
        repository: previewRequest.repositoryName,
        sourceUpgrade: previewRequest.sourceUpgrade,
      })
      if (activeReleaseRef.current !== previewReleaseKey || targetVersionRef.current !== previewRequest.targetVersion || editedUpgradeYamlRef.current !== previewYaml || JSON.stringify(selectedSourceRef.current) !== JSON.stringify(previewRequest.sourceUpgrade ?? null)) return
      setUpgradePreview(result)
      setUpgradePreviewRequest(previewRequest)
      setShowUpgradePreview(true)
    } catch (error) {
      if (activeReleaseRef.current === previewReleaseKey && error instanceof HelmSourceSelectionError) reopenSourcePicker(error.message)
      return
    }
  }

  const runUpgrade = async (versionToApply: string, editedValuesOverride: Record<string, unknown> | undefined, repositoryName: string | undefined, sourceUpgrade?: SourceUpgradeSelection) => {
    if (!versionToApply || (selectedSourceRef.current && !sourceUpgrade)) return

    let editedValues = editedValuesOverride
    if (editedValues === undefined && adjustValues) {
      if (upgradeValuesLoading || upgradeValuesError || !upgradeValuesSeeded) return
      editedValues = getEditedUpgradeValues() ?? undefined
      if (!editedValues) return
    }

    const operationReleaseKey = releaseKey
    setShowUpgradePreview(false)
    setIsUpgrading(true)
    setUpgradeProgress([])

    try {
      await upgradeWithProgress(
        helmNamespace,
        release.name,
        versionToApply,
        repositoryName,
        (event) => {
          if (activeReleaseRef.current === operationReleaseKey && event.type === 'progress' && event.message) {
            setUpgradeProgress(prev => [...prev, {
              phase: event.phase || 'progress',
              message: event.message || '',
            }])
          }
        },
        editedValues,
        sourceUpgrade
      )

      if (activeReleaseRef.current !== operationReleaseKey) return
      setUpgradeProgress(prev => [...prev, {
        phase: 'complete',
        message: `Successfully upgraded to ${versionToApply}`,
      }])

      // Invalidate queries
      queryClient.invalidateQueries({ queryKey: ['helm-releases'] })
      queryClient.invalidateQueries({ queryKey: ['helm-release', helmNamespace, release.name] })
      queryClient.invalidateQueries({ queryKey: ['helm-upgrade-info', helmNamespace, release.name] })
      queryClient.invalidateQueries({ queryKey: ['helm-values', helmNamespace, release.name] })
      queryClient.invalidateQueries({ queryKey: ['helm-batch-upgrade-info'] })

      setTimeout(() => {
        if (activeReleaseRef.current !== operationReleaseKey) return
        setShowUpgradeConfirm(false)
        queryClient.invalidateQueries({queryKey:['helm-source-status',helmNamespace,release.name]})
        queryClient.invalidateQueries({queryKey:['helm-source-versions',helmNamespace,release.name]})
        resetUpgradeDialog()
        refetch()
        switchTab('resources')
      }, 1500)
    } catch (err) {
      if (activeReleaseRef.current !== operationReleaseKey) return
      const message = err instanceof Error ? err.message : 'Upgrade failed'
      if (sourceUpgrade || err instanceof HelmSourceSelectionError) { reopenSourcePicker(message); return }
      setUpgradeProgress(prev => [...prev, { phase: 'error', message }])
    } finally {
      if (activeReleaseRef.current === operationReleaseKey) setIsUpgrading(false)
    }
  }

  const handleUpgradeConfirm = () => {
    if (selectedSourceUpgrade) { void handleUpgradePreview(); return }
    void runUpgrade(targetVersion, undefined, upgradeInfo?.repositoryName)
  }

  const handleApplyUpgradePreview = () => {
    if (!upgradePreviewRequest) return
    if (upgradePreviewRequest.sourceUpgrade && (targetVersionRef.current !== upgradePreviewRequest.targetVersion || editedUpgradeYamlRef.current !== upgradePreviewRequest.sourceYaml || JSON.stringify(selectedSourceRef.current) !== JSON.stringify(upgradePreviewRequest.sourceUpgrade))) return
    const selection = upgradePreviewRequest.sourceUpgrade
      ? { ...upgradePreviewRequest.sourceUpgrade, previewDigest: upgradePreview?.previewDigest }
      : undefined
    void runUpgrade(upgradePreviewRequest.targetVersion, upgradePreviewRequest.values, upgradePreviewRequest.repositoryName, selection)
  }

  const tabs: { id: TabId; label: string; icon: typeof Package }[] = [
    { id: 'overview', label: 'Overview', icon: Package },
    { id: 'history', label: 'History', icon: History },
    { id: 'manifest', label: 'Manifest', icon: Code },
    { id: 'values', label: 'Values', icon: Settings },
    { id: 'resources', label: 'Resources', icon: Link2 },
    { id: 'hooks', label: 'Hooks', icon: Anchor },
  ]

  return (
    <>
      {/* Header */}
      <div className="border-b border-theme-border shrink-0">
        <div className="flex items-center justify-between px-4 pt-3 pb-2">
          <div className="flex items-center gap-2 flex-wrap">
            <span className={clsx('badge', SEVERITY_BADGE.info)}>
              Helm Release
            </span>
            {releaseDetail && (
              <span className={clsx('badge', getHelmStatusColor(releaseDetail.status))}>
                {releaseDetail.status}
              </span>
            )}
            {/* Upgrade indicator */}
            {upgradeLoading ? (
              <span className="badge bg-theme-hover/50 text-theme-text-secondary animate-pulse">
                checking...
              </span>
            ) : upgradeError ? (
              <Tooltip content={upgradeErrorMessage ?? ''}>
              <span
                className="badge bg-theme-hover/50 text-theme-text-secondary"
              >
                upgrade check failed
              </span>
              </Tooltip>
            ) : upgradeInfo?.updateAvailable && (otherController || hiddenK3s) ? (
              // The controller owns upgrades. Its source is linked below when readable.
              null
            ) : upgradeInfo?.updateAvailable && (managedByProfile || releaseDetail?.managedByFlux || releaseDetail?.managedByFluxHelmRelease) ? (
              // Route-only for GitOps-managed releases: a direct `helm upgrade`
              // may be reconciled back, so surface the available version as info.
              <Tooltip content={managers ? remoteUpgradeHint(managers, upgradeInfo.latestVersion) : releaseDetail?.managedByFluxHelmRelease
                ? `${upgradeInfo.latestVersion} available - managed by Flux. Upgrade its HelmRelease from the GitOps view; direct Helm changes may be reconciled back.`
                : `${upgradeInfo.latestVersion} available - managed by Flux. Ask the HelmRelease owner to upgrade it; Radar cannot show you the owning HelmRelease.`}>
              <span className={clsx('badge', SEVERITY_BADGE.warning, 'opacity-90')}>
                <ArrowUpCircle className="w-3 h-3" />
                {upgradeInfo.latestVersion ?? 'Update available'}
              </span>
              </Tooltip>
            ) : upgradeInfo?.updateAvailable ? (
              <Tooltip content={canHelmWrite ? `Click to upgrade: ${upgradeInfo.currentVersion} → ${upgradeInfo.latestVersion}${upgradeInfo.repositoryName ? ` (${upgradeInfo.repositoryName})` : upgradeInfo.sourceType === 'oci' ? ' (OCI)' : ''}` : helmActReason}>
              <button
                onClick={() => setShowUpgradeConfirm(true)}
                disabled={!canHelmWrite}
                className={clsx(
                  'badge transition-colors disabled:pointer-events-none', SEVERITY_BADGE.warning,
                  canHelmWrite ? 'hover:bg-amber-500/30 cursor-pointer' : 'opacity-50 cursor-not-allowed'
                )}
              >
                <ArrowUpCircle className="w-3 h-3" />
                {upgradeInfo.latestVersion}
              </button>
              </Tooltip>
            ) : upgradeInfo && !upgradeInfo.error ? (
              <Tooltip content="Chart is up to date">
              <span className={clsx('badge', SEVERITY_BADGE.success)}>
                latest
              </span>
              </Tooltip>
            ) : upgradeInfo?.error ? (
              // Until the release loads, who manages its source isn't known.
              !releaseDetail || managedOutsideHelm ? null : (releaseDetail?.managedByFlux || releaseDetail?.managedByFluxHelmRelease) ? (
                // Keep source changes with Flux even when its controller link is hidden.
                <Tooltip content={releaseDetail?.managedByFluxHelmRelease
                  ? "Chart source is managed by Flux. Track upgrades from its HelmRelease in the GitOps view."
                  : "Chart source is managed by Flux. Ask the HelmRelease owner to manage upgrades; Radar cannot show you the owning HelmRelease."}>
                <span className="badge bg-theme-hover/50 text-theme-text-secondary">
                  source via GitOps
                </span>
                </Tooltip>
              ) : upgradeSourceIssue && (!canChooseSource || !isUpgradeSourceIssueActionable(upgradeSourceIssue)) ? (
                <Tooltip content={getUpgradeSourceIssueTooltip(upgradeSourceIssue, canChooseSource, chooseSourceReason)}>
                <span className="badge bg-theme-hover/50 text-theme-text-secondary">
                  <Link2 className="w-3 h-3" />
                  {getUpgradeSourceIssueLabel(upgradeSourceIssue, canChooseSource)}
                </span>
                </Tooltip>
              ) : upgradeSourceIssue ? (
                <Tooltip content={getUpgradeSourceIssueTooltip(upgradeSourceIssue, canChooseSource, chooseSourceReason)}>
                <button
                  type="button"
                  onClick={() => setShowTrackSource(true)}
                  className="badge cursor-pointer bg-theme-hover/50 text-theme-text-secondary transition-colors hover:bg-theme-hover"
                >
                  <Link2 className="w-3 h-3" />
                  {getUpgradeSourceIssueLabel(upgradeSourceIssue, canChooseSource)}
                </button>
                </Tooltip>
              ) : (
                <Tooltip content={upgradeInfo.error}>
                <span className="badge bg-theme-hover/50 text-theme-text-secondary">
                  chart source unresolved
                </span>
                </Tooltip>
              )
            ) : null}
          </div>
          <div className="flex items-center gap-1">
            {releaseDetail && sourceFeature.support === 'supported' && !releaseDetail.managedByFlux && !releaseDetail.managedByFluxHelmRelease && !managedOutsideHelm && <Tooltip content="Choose chart source">
              <button type="button" aria-label="Choose chart source" disabled={!canHelmWrite} onClick={() => setShowTrackSource(true)} className="p-1.5 text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-elevated rounded disabled:opacity-50"><Link2 className="w-4 h-4" /></button>
            </Tooltip>}
            <Tooltip content="Refresh">
            <button
              onClick={refetch}
              disabled={isRefreshAnimating}
              className="p-1.5 text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-elevated rounded disabled:opacity-50 disabled:pointer-events-none"
            >
              <RefreshCw className={clsx('w-4 h-4', isRefreshAnimating && 'animate-spin')} />
            </button>
            </Tooltip>
            <Tooltip content={canHelmWrite ? 'Uninstall release' : helmActReason}>
            <button
              onClick={() => setShowUninstallConfirm(true)}
              disabled={!canHelmWrite}
              className={clsx(
                'p-1.5 rounded disabled:pointer-events-none',
                canHelmWrite
                  ? 'text-theme-text-secondary hover:text-red-400 hover:bg-red-500/10'
                  : 'text-theme-text-disabled cursor-not-allowed'
              )}
            >
              <Trash2 className="w-4 h-4" />
            </button>
            </Tooltip>
            <Tooltip content="Close (Esc)">
            <button onClick={onClose} className="p-1.5 text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-elevated rounded">
              <X className="w-4 h-4" />
            </button>
            </Tooltip>
          </div>
        </div>

        {/* Name and namespace */}
        <div className="px-4 pb-3">
          <div className="flex items-center gap-2">
            <Package className="w-5 h-5 text-purple-400" />
            <h2 className="text-lg font-semibold text-theme-text-primary truncate">{release.name}</h2>
            <Tooltip content="Copy name" wrapperClassName="shrink-0">
            <button
              onClick={() => copyToClipboard(release.name, 'name')}
              className="p-1 text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-elevated rounded shrink-0"
            >
              {copied === 'name' ? <Check className="w-3.5 h-3.5 text-green-400" /> : <Copy className="w-3.5 h-3.5" />}
            </button>
            </Tooltip>
          </div>
          <p className="text-sm text-theme-text-tertiary">{release.namespace}</p>
          {releaseDetail?.managedByFlux && !releaseDetail.managedByFluxHelmRelease && (
            <Tooltip content="The owning Flux HelmRelease's namespace isn't available in this view, or Radar couldn't check your access. Manage this release through Flux; direct Helm changes may be reconciled back." wrapperClassName="mt-1">
            <span className="inline-flex items-center gap-1 mt-1 text-xs text-theme-text-secondary">
              <GitBranch className="w-3 h-3" />Managed by Flux
            </span>
            </Tooltip>
          )}
          {releaseDetail?.managedByFluxHelmRelease && (
            <Tooltip content={`Installed by Flux helm-controller via HelmRelease ${releaseDetail.managedByFluxHelmRelease}. Direct Helm changes may be reconciled back.`} wrapperClassName="mt-1">
            <button
              type="button"
              onClick={() => {
                const [ns, name] = releaseDetail.managedByFluxHelmRelease!.split('/')
                navigate(`/gitops/detail/helmreleases/${encodeURIComponent(ns || '_')}/${encodeURIComponent(name)}`)
              }}
              className="inline-flex items-center gap-1 rounded border border-amber-500/40 bg-amber-500/10 px-1.5 py-0.5 text-[11px] text-amber-700 dark:text-amber-400 hover:bg-amber-500/20 transition-colors"
            >
              <GitBranch className="w-3 h-3" />
              Managed by Flux · {releaseDetail.managedByFluxHelmRelease}
            </button>
            </Tooltip>
          )}
          {managers && <RemoteManagerLinks managers={managers} variant="note" />}
          {otherController && <ReleaseControllerNote controller={otherController} onNavigateToResource={onNavigateToResource} />}
          {hiddenK3s && (
            <Tooltip content={HIDDEN_K3S_TEXT} wrapperClassName="mt-1">
            <span className="inline-flex items-center gap-1 mt-1 text-xs text-theme-text-secondary">
              <Server className="w-3 h-3" />Managed by k3s
            </span>
            </Tooltip>
          )}
        </div>

        {/* Tabs */}
        <div className="flex items-center gap-1 px-4 pb-2 overflow-x-auto">
          {tabs.map((tab) => (
            <button
              key={tab.id}
              onClick={() => switchTab(tab.id)}
              className={clsx(
                'flex items-center gap-1.5 px-3 py-1.5 text-sm rounded-md transition-colors whitespace-nowrap',
                activeTab === tab.id
                  ? 'bg-theme-elevated text-theme-text-primary'
                  : 'text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-elevated/50'
              )}
            >
              <tab.icon className="w-3.5 h-3.5" />
              {tab.label}
            </button>
          ))}
        </div>
      </div>

      {/* Content */}
      <div className="flex-1 overflow-y-auto" style={{ viewTransitionName: 'helm-drawer-content' }}>
        {!releaseDetail ? (
          <FetchResult loading={isLoading} error={releaseError} notFoundMessage="Release not found" className="h-32" />
        ) : (
          <>
            <HelmOperationBanner
              operation={releaseDetail.lastOperation}
              operationInsight={releaseDetail.operationInsight}
              rollback={suggestedRevision && handleRollbackRequest && !releaseError
                ? { revision: suggestedRevision, onRequest: handleRollbackRequest }
                : undefined}
              releaseNamespace={releaseDetail.namespace}
              managedByFlux={releaseDetail.managedByFlux}
              managedByFluxHelmRelease={releaseDetail.managedByFluxHelmRelease}
              otherController={otherController}
              hookDiagnostics={releaseDetail.hookDiagnostics}
              onCompare={handleCompareRevisions}
              onNavigateToResource={onNavigateToResource}
            />
            {activeTab === 'overview' && (
              <OverviewTab release={releaseDetail} onCopy={copyToClipboard} copied={copied} />
            )}
            {activeTab === 'history' && (
              <RevisionHistory
                history={releaseDetail.history}
                currentRevision={releaseDetail.revision}
                operations={mergeHelmOperations(releaseDetail.operations, releaseDetail.lastOperation)}
                onViewRevision={handleViewRevision}
                onCompare={handleCompareRevisions}
                onRollback={handleRollbackRequest}
              />
            )}
            {activeTab === 'manifest' && (
              <ManifestViewer
                manifest={manifest || ''}
                isLoading={manifestLoading}
                revision={selectedRevision}
                onCopy={(text) => copyToClipboard(text, 'manifest')}
                copied={copied === 'manifest'}
              />
            )}
            {activeTab === 'values' && (
              <ValuesViewer
                values={values}
                isLoading={valuesLoading}
                error={valuesError}
                showEffectiveValues={showEffectiveValues}
                onToggleEffectiveValues={setShowEffectiveValues}
                onCopy={(text) => copyToClipboard(text, 'values')}
                copied={copied === 'values'}
                namespace={helmNamespace}
                name={release.name}
                revision={selectedRevision}
                currentRevision={releaseDetail.revision}
                onApplySuccess={() => refetch()}
                onRetry={() => void refetchValues()}
              />
            )}
            {activeTab === 'resources' && (
              <OwnedResources
                resources={releaseDetail.resources}
                onNavigate={onNavigateToResource}
              />
            )}
            {activeTab === 'hooks' && (
              <HooksTab hooks={releaseDetail.hooks || []} hookDiagnostics={releaseDetail.hookDiagnostics || []} />
            )}
          </>
        )}
      </div>

      {/* Rollback confirmation dialog */}
      <ConfirmDialog
        open={rollbackRevision !== null}
        onClose={() => {
          setRollbackRevision(null)
          setRollbackProgress([])
          if (isRollingBack) {
            setIsRollingBack(false)
            switchTab('resources')
          }
        }}
        onConfirm={handleRollbackConfirm}
        title="Rollback Release"
        message={`Rollback "${release.name}" to revision ${rollbackRevision}?`}
        details={rollbackProgress.length === 0
          ? `This will create a new revision that reverts the release to the state it was in at revision ${rollbackRevision}. The rollback will be applied to your cluster immediately.`
          : undefined
        }
        confirmLabel="Rollback"
        variant="warning"
        isLoading={isRollingBack}
        isClosable
      >
        {rollbackProgress.length > 0 && <ProgressLog entries={rollbackProgress} />}
      </ConfirmDialog>

      {/* Uninstall confirmation dialog */}
      <ConfirmDialog
        open={showUninstallConfirm}
        onClose={() => setShowUninstallConfirm(false)}
        onConfirm={handleUninstallConfirm}
        title="Uninstall Release"
        message={`Are you sure you want to uninstall "${release.name}"?`}
        details={`This will remove the Helm release and all associated Kubernetes resources from the "${release.namespace}" namespace. This action cannot be undone.`}
        confirmLabel="Uninstall"
        variant="danger"
        isLoading={uninstallMutation.isPending}
      />

      {/* Upgrade confirmation dialog */}
      <ConfirmDialog
        open={showUpgradeConfirm && allowUpgradeDialog}
        onClose={() => {
          setShowUpgradeConfirm(false)
          resetUpgradeDialog()
          if (isUpgrading) {
            // Upgrade continues server-side — switch to resources tab to monitor
            setIsUpgrading(false)
            switchTab('resources')
          }
        }}
        onConfirm={handleUpgradeConfirm}
        title={selectedSourceUpgrade ? 'Upgrade from selected source' : 'Upgrade Release'}
        message={`Upgrade "${release.name}" to version ${targetVersion}?`}
        details={upgradeProgress.length === 0
          ? selectedSourceUpgrade ? 'Review the selected chart and settings. Nothing is applied until you confirm the preview.' : `The chart will move from version ${upgradeInfo?.currentVersion} to ${targetVersion}. ${adjustValues ? 'Your edited values will be applied.' : 'Your existing values will be preserved.'} The change is applied to your cluster immediately.`
          : undefined
        }
        confirmLabel={selectedSourceUpgrade ? 'Preview selected source' : isDowngrade ? 'Downgrade' : 'Upgrade'}
        variant="warning"
        isLoading={isUpgrading}
        confirmDisabled={!targetVersion || Boolean(selectedSourceUpgrade && availableVersionsError) || isPreviewingUpgrade || (adjustValues && (upgradeValuesLoading || !!upgradeValuesError || !upgradeValuesSeeded || !!upgradeYamlError))}
        isClosable
        className="max-w-2xl"
      >
        {selectedSourceUpgrade && <div className="mb-3 rounded-lg border border-theme-border p-3 text-sm">
          <p>Last recorded source: <span className="font-mono break-all">{selectedSourceUpgrade.expectedSource?.url ?? selectedSourceUpgrade.expectedSource?.reference ?? 'Not recorded'}</span></p>
          <p className="mt-1">Selected source: <span className="font-mono break-all">{selectedSourceUpgrade.source.url ?? selectedSourceUpgrade.source.reference}</span></p>
          <p className="mt-1 text-theme-text-secondary">Review your settings and the resource changes. A different source can remove resources or require different settings. Helm does not upgrade CRDs from the chart's crds directory.</p>
        </div>}
        {upgradeProgress.length === 0 && (
          <div className="mb-1">
            <label
              id="upgrade-version-label"
              htmlFor={selectableVersions ? 'upgrade-version' : undefined}
              className="block text-sm font-medium text-theme-text-secondary mb-1.5"
            >
              Target version
            </label>
            {availableVersionsLoading ? (
              <div
                aria-labelledby="upgrade-version-label"
                aria-live="polite"
                className="flex h-10 items-center gap-2 rounded-lg border border-theme-border-light bg-theme-elevated px-3 text-sm text-theme-text-secondary"
              >
                <Loader2 className="h-4 w-4 animate-spin" />
                Loading available versions...
              </div>
            ) : selectableVersions ? (
              <select
                id="upgrade-version"
                value={targetVersion}
                onChange={(e) => {
                  targetVersionRef.current = e.target.value
                  setSelectedVersion(e.target.value)
                }}
                disabled={isUpgrading || isPreviewingUpgrade}
                className="w-full px-3 py-2 bg-theme-elevated border border-theme-border-light rounded-lg text-sm text-theme-text-primary focus:outline-none focus:ring-2 focus:ring-accent disabled:opacity-50"
              >
                {selectableVersions.map(({ version: v, selectable }) => (
                  <option key={v} value={v} disabled={!selectable}>
                    {v}
                    {v === (selectedSourceUpgrade ? sourceVersions.data?.[0] : upgradeInfo?.latestVersion) ? ' (latest)' : ''}
                    {v === upgradeInfo?.currentVersion ? (selectable ? ' (current)' : selectedSourceUpgrade ? ' (current, not in this source)' : ' (current, no longer in the repository)') : ''}
                  </option>
                ))}
              </select>
            ) : (
              <div
                aria-labelledby="upgrade-version-label"
                className="flex h-10 items-center rounded-lg border border-theme-border-light bg-theme-elevated px-3 text-sm text-theme-text-primary"
              >
                {targetVersion}
              </div>
            )}
            {isDowngrade && (
              <p className="mt-1 text-xs text-amber-600 dark:text-amber-400">
                This is a downgrade from {upgradeInfo?.currentVersion}.
              </p>
            )}
            {selectedSourceUpgrade && !availableVersionsLoading && !availableVersionsError && availableVersions?.length === 0 && <p role="status" className="mt-2 text-sm text-theme-text-secondary">This source does not list versions of {releaseDetail?.chart || 'this chart'}. Choose another source.</p>}
            {availableVersionsError && (
              <p className="mt-1 text-xs text-theme-text-tertiary">
                {selectedSourceUpgrade ? `Could not read this source's versions: ${availableVersionsError instanceof Error ? availableVersionsError.message : 'Request failed'}. Select another source or retry.` : 'Version list unavailable; using the detected target version.'}
              </p>
            )}
            {availableVersions && availableVersions.length >= 50 && (
              <p className="mt-1 text-xs text-theme-text-tertiary">
                Showing the 50 newest versions.
              </p>
            )}
          </div>
        )}
        {upgradeProgress.length === 0 && canHelmWrite && (!isPhone || adjustValues) && (
          <div className="mt-3 border-t border-theme-border pt-3">
            <Tooltip content="Edit the user-supplied Helm values that Radar will pass to this upgrade.">
              <button
                type="button"
                onClick={handleToggleAdjustValues}
                disabled={isUpgrading || isPreviewingUpgrade || Boolean(selectedSourceUpgrade)}
                aria-expanded={adjustValues}
                aria-controls="helm-upgrade-values-panel"
                className="flex items-center gap-1.5 text-sm font-medium text-theme-text-secondary hover:text-theme-text-primary disabled:opacity-50"
              >
                <CollapseChevron open={adjustValues} className="w-4 h-4" />
                <SlidersHorizontal className="w-3.5 h-3.5" />
                {selectedSourceUpgrade ? 'Review your settings' : 'Adjust your values (optional)'}
              </button>
            </Tooltip>
            {/* unmountOnExit: the editor (uncontrolled textarea + seeded values)
                must reset between opens, and the values query only runs while
                the panel is open. */}
            <Collapse open={adjustValues} unmountOnExit id="helm-upgrade-values-panel">
                  <div className="mt-2">
                    <p className="mb-2 text-xs text-theme-text-tertiary">
                      These are your current settings — edit them to carry into {targetVersion}. What you see here is exactly what gets applied.
                    </p>
                    {upgradeValuesError && (
                      <div className="mt-2 px-3 py-2 text-xs text-red-400 bg-red-500/10 border border-red-500/30 rounded">
                        Couldn’t load current values: {upgradeValuesError instanceof Error ? upgradeValuesError.message : 'Unknown error'}
                      </div>
                    )}
                    {(upgradeValuesLoading || !upgradeValuesSeeded) && (
                      <div className="flex min-h-[180px] items-center gap-2 rounded border border-theme-border bg-theme-elevated px-3 text-sm text-theme-text-secondary">
                        <Loader2 className="w-4 h-4 animate-spin" />
                        Loading current values...
                      </div>
                    )}
                    {!upgradeValuesLoading && !upgradeValuesError && upgradeValuesSeeded && (
                      <textarea
                        defaultValue={editedUpgradeYaml}
                        onChange={(event) => {
                          editedUpgradeYamlRef.current = event.target.value
                          if (upgradeYamlError) setUpgradeYamlError(null)
                        }}
                        onBlur={() => setUpgradeYamlError(parseUpgradeValuesYaml(editedUpgradeYamlRef.current).error)}
                        aria-label="Edited Helm values YAML"
                        readOnly={isPreviewingUpgrade || isUpgrading}
                        spellCheck={false}
                        autoCorrect="off"
                        autoCapitalize="off"
                        rows={9}
                        className="max-h-[360px] min-h-[180px] w-full resize-y rounded-lg border border-theme-border bg-theme-elevated px-3 py-2 font-mono text-xs leading-5 text-theme-text-primary placeholder:text-theme-text-tertiary focus:border-accent focus:outline-none focus:ring-2 focus:ring-accent/30 read-only:opacity-70"
                      />
                    )}
                    {upgradeYamlError && (
                      <AlertBanner variant="error" title="Check your values" message={upgradeYamlError} className="mt-2" />
                    )}
                    {upgradePreviewMutation.error && (
                      <AlertBanner variant="error" title={`Couldn’t preview against ${targetVersion}`} message={<>{upgradePreviewMutation.error.message}. {selectedSourceUpgrade ? 'Preview must succeed before you can apply this source.' : 'You can still upgrade.'}</>} className="mt-2" />
                    )}
                    <div className="mt-2 flex justify-end">
                      <Tooltip
                        content="Render this release with the selected chart version and edited values, then show the manifest diff. Nothing is applied until you confirm from the preview."
                        wrapperClassName="shrink-0"
                      >
                        <button
                          type="button"
                          onClick={handleUpgradePreview}
                          disabled={upgradeValuesLoading || !!upgradeValuesError || !upgradeValuesSeeded || !!upgradeYamlError || isPreviewingUpgrade || isUpgrading}
                          className="flex items-center gap-1 px-2.5 py-1 text-xs text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-elevated rounded border border-theme-border disabled:opacity-50 disabled:cursor-not-allowed"
                        >
                          {upgradePreviewMutation.isPending ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Eye className="w-3.5 h-3.5" />}
                          Preview what changes
                        </button>
                      </Tooltip>
                    </div>
                  </div>
            </Collapse>
          </div>
        )}
        {upgradeProgress.length > 0 && <ProgressLog entries={upgradeProgress} />}
      </ConfirmDialog>

      {allowUpgradeDialog && showUpgradePreview && upgradePreview && upgradePreviewRequest && (
        <ValuesDiffPreview
          previewData={upgradePreview}
          onClose={() => setShowUpgradePreview(false)}
          onApply={handleApplyUpgradePreview}
          isApplying={isUpgrading}
          notice={upgradePreviewRequest.sourceUpgrade ? `Selected source: ${upgradePreviewRequest.sourceUpgrade.source.url ?? upgradePreviewRequest.sourceUpgrade.source.reference}. Preview shows rendered changes, not a guarantee that hooks, data or immutable fields are compatible. Baseline revision: ${upgradePreview.baselineRevision ?? 'unknown'}, recorded source: ${upgradePreview.baselineSource?.url ?? upgradePreview.baselineSource?.reference ?? 'not recorded'}.` : undefined}
          title={`Preview upgrade to ${upgradePreviewRequest.targetVersion}`}
          applyLabel={upgradePreviewRequest.sourceUpgrade ? 'Use selected source' : upgradeInfo?.currentVersion && compareVersions(upgradePreviewRequest.targetVersion, upgradeInfo.currentVersion) === -1 ? 'Downgrade' : 'Upgrade'}
        />
      )}

      <TrackChartSourceDialog
        operationError={sourceRetryMessage}
        onSelectUpgradeSource={(selection) => {
          const retryYaml = sourceRetryYaml
          resetUpgradeDialog()
          setSourceRetryMessage(null)
          setSourceRetryYaml(null)
          if (retryYaml !== null) {
            setEditedUpgradeYaml(retryYaml)
            editedUpgradeYamlRef.current = retryYaml
            setUpgradeValuesSeeded(true)
          }
          selectedSourceRef.current = selection
          setSelectedSourceUpgrade(selection)
          setAdjustValues(true)
          setShowTrackSource(false)
          setShowUpgradeConfirm(true)
        }}
        open={showTrackSource && !managedByProfile}
        onClose={() => { setShowTrackSource(false); setSourceRetryMessage(null); setSourceRetryYaml(null) }}
        chartName={releaseDetail?.chart}
        namespace={helmNamespace}
        releaseName={release.name}
        sourceIssue={upgradeSourceIssue}
        sourceError={upgradeInfo?.error}
      />
    </>
  )
}

function userSuppliedToYaml(userSupplied: Record<string, unknown> | undefined): string {
  if (!userSupplied || Object.keys(userSupplied).length === 0) return ''
  return yaml.stringify(userSupplied, { lineWidth: 0 })
}

// Shared progress log for streaming Helm operations
function ProgressLog({ entries }: { entries: { phase: string; message: string }[] }) {
  return (
    <div className="space-y-1.5 max-h-48 overflow-auto">
      {entries.map((log, i) => (
        <div key={i} className="flex items-start gap-2 text-xs">
          <span className={clsx(
            'px-1.5 py-0.5 rounded font-medium shrink-0',
            log.phase === 'error' ? SEVERITY_BADGE.error :
            log.phase === 'complete' ? SEVERITY_BADGE.success :
            SEVERITY_BADGE.info
          )}>
            {log.phase}
          </span>
          <span className={clsx(
            log.phase === 'error' ? SEVERITY_TEXT.error :
            log.phase === 'complete' ? SEVERITY_TEXT.success :
            'text-theme-text-secondary'
          )}>
            {log.message}
          </span>
        </div>
      ))}
    </div>
  )
}

function mergeHelmOperations(operations: HelmOperation[] | undefined, lastOperation: HelmOperation | undefined): HelmOperation[] {
  const merged: HelmOperation[] = []
  const seen = new Set<string>()
  for (const op of [...(operations || []), ...(lastOperation ? [lastOperation] : [])]) {
    const key = helmOperationKey(op)
    if (seen.has(key)) continue
    seen.add(key)
    merged.push(op)
  }
  return merged
}

function helmOperationKey(operation: HelmOperation): string {
  return [
    operation.kind,
    operation.status,
    operation.revision || 0,
    operation.failedRevision || 0,
    operation.rollbackRevision || 0,
    operation.targetRevision || 0,
  ].join(':')
}

interface RollbackSuggestion {
  revision: number
  onRequest: (revision: number) => void
}

function HelmOperationBanner({
  operation,
  operationInsight,
  rollback,
  releaseNamespace,
  managedByFlux,
  managedByFluxHelmRelease,
  otherController,
  hookDiagnostics,
  onCompare,
  onNavigateToResource,
}: {
  operation?: HelmOperation
  operationInsight?: HelmOperationInsight
  rollback?: RollbackSuggestion
  releaseNamespace: string
  managedByFlux?: boolean
  managedByFluxHelmRelease?: string
  otherController?: HelmReleaseController
  hookDiagnostics?: HookDiagnostic[]
  onCompare?: (rev1: number, rev2: number) => void
  onNavigateToResource?: NavigateToResource
}) {
  const primaryHookDiagnostic = hookDiagnostics?.[0]
  if ((!operation || !shouldShowOperationBanner(operation)) && !primaryHookDiagnostic) {
    return null
  }
  if (!operation || !shouldShowOperationBanner(operation)) {
    const tone = hookDiagnosticTone(primaryHookDiagnostic!)
    return (
      <div className="m-4 mb-0 card-inner-lg">
        <div className="flex items-start gap-3">
          <AlertTriangle className={clsx('mt-0.5 h-5 w-5 shrink-0', SEVERITY_TEXT[tone])} />
          <div className="min-w-0 flex-1">
            <div className="flex flex-wrap items-center gap-2">
              <span className="text-sm font-medium text-theme-text-primary">Helm hook needs attention</span>
              <span className={clsx('badge-sm', SEVERITY_BADGE[tone])}>{primaryHookDiagnostic!.phase}</span>
            </div>
            <HookSignal diagnostic={primaryHookDiagnostic!} />
          </div>
        </div>
      </div>
    )
  }

  const isFailure = operation.status === 'failed'
  const isPending = operation.status === 'stuck_pending'
  const tone: 'error' | 'warning' | 'info' = isFailure ? 'error' : operation.kind === 'rollback' ? 'info' : 'warning'
  const Icon = operation.kind === 'upgrade_rolled_back' || operation.kind === 'rollback' ? RotateCcw : isPending ? Clock : AlertTriangle
  const title = operationTitle(operation)
  const statusLabel = operation.status.replace(/_/g, ' ')
  const showStatusBadge = !(operation.status === 'failed' && title.toLowerCase().includes('failed'))
  const rawMessage = operation.rawMessage?.trim()
  const hasRawMessage = !!rawMessage && rawMessage !== operation.message.trim()

  return (
    <div className="m-4 mb-0 card-inner-lg">
      <div className="flex items-start gap-3">
        <Icon className={clsx('mt-0.5 h-5 w-5 shrink-0', SEVERITY_TEXT[tone])} />
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-center gap-2">
            <span className="text-sm font-medium text-theme-text-primary">{title}</span>
            {showStatusBadge && (
              <span className={clsx('badge-sm', SEVERITY_BADGE[tone])}>{statusLabel}</span>
            )}
            <OperationRevisionChips operation={operation} />
          </div>
          <p className="mt-1 text-sm text-theme-text-secondary">{operation.message}</p>
          {hasRawMessage && (
            <Disclosure className="mt-2" summaryClassName="select-none text-xs font-medium text-theme-text-tertiary hover:text-theme-text-secondary" summary="Show raw Helm error">
              <pre className="mt-2 max-h-32 overflow-auto whitespace-pre-wrap break-words rounded bg-theme-well/60 p-2 font-mono text-[11px] leading-relaxed text-theme-text-tertiary">
                {rawMessage}
              </pre>
            </Disclosure>
          )}
          {operation.failureDescription && !hasRawMessage && (
            <Tooltip content={operation.failureDescription} wrapperClassName="mt-1 flex">
              <span className="line-clamp-2 text-xs text-theme-text-tertiary">
                {operation.failureDescription}
              </span>
            </Tooltip>
          )}
          {operation.kind === 'upgrade_rolled_back' && (
            <p className="mt-1 text-xs text-theme-text-tertiary">
              Helm history does not record whether <code className="inline-code text-[11px]">--atomic</code> was set; the rollback is inferred from adjacent release revisions.
            </p>
          )}
          {isPending && rollback && (
            <p className="mt-1 text-sm text-warning-text">Check that the upgrade has stopped before rolling back.</p>
          )}
          <OperationInsightSignals
            insight={operationInsight}
            rollback={rollback}
            releaseNamespace={releaseNamespace}
            onCompare={onCompare}
            onNavigateToResource={onNavigateToResource}
          />
          {primaryHookDiagnostic && <HookSignal diagnostic={primaryHookDiagnostic} />}
          {(managedByFlux || managedByFluxHelmRelease) && (
            <p className="mt-1 text-xs text-theme-text-tertiary">
              Managed by Flux{managedByFluxHelmRelease ? ` HelmRelease ${managedByFluxHelmRelease}` : ''}. Direct Helm changes may be reconciled back.
            </p>
          )}
          {otherController && <p className="mt-1 text-xs text-theme-text-tertiary">{controllerManagedText(otherController)}</p>}
        </div>
      </div>
    </div>
  )
}

function OperationInsightSignals({
  insight,
  rollback,
  releaseNamespace,
  onCompare,
  onNavigateToResource,
}: {
  insight?: HelmOperationInsight
  rollback?: RollbackSuggestion
  releaseNamespace: string
  onCompare?: (rev1: number, rev2: number) => void
  onNavigateToResource?: NavigateToResource
}) {
  const compare = insight?.suggestedCompare
  const primaryResource = insight?.primaryResource
  const relatedCount = primaryResource
    ? Math.max(0, (insight?.signalCount ?? 0) - 1)
    : insight?.relatedResources?.length ?? 0
  const showCompare = compare && onCompare
  if (!primaryResource && !showCompare && !rollback) {
    return null
  }

  return (
    <div className="mt-2 space-y-2">
      {primaryResource && (
        <PrimaryOperationResourceSignal
          resource={primaryResource}
          releaseNamespace={releaseNamespace}
          relatedCount={relatedCount}
          onNavigateToResource={onNavigateToResource}
        />
      )}
      {(showCompare || rollback) && (
        <div className="flex flex-wrap items-center gap-2">
          {showCompare && (
            <Tooltip content={compare.reason || 'Compare the two Helm revisions'}>
              <button
                type="button"
                onClick={() => onCompare(compare.revision1, compare.revision2)}
                className="inline-flex items-center gap-1.5 rounded-md border border-theme-border-light bg-theme-elevated px-2.5 py-1.5 text-xs font-medium text-theme-text-primary shadow-theme-sm transition-colors hover:bg-theme-hover focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
              >
                <GitCompare className="h-3.5 w-3.5" />
                Compare rev {compare.revision1} to {compare.revision2}
              </button>
            </Tooltip>
          )}
          {rollback && (
            <button type="button" onClick={() => rollback.onRequest(rollback.revision)} className={objectActionClass('write')}>
              <RotateCcw className="h-3.5 w-3.5" />
              Roll back to revision {rollback.revision}
            </button>
          )}
        </div>
      )}
    </div>
  )
}

function PrimaryOperationResourceSignal({
  resource,
  releaseNamespace,
  relatedCount,
  onNavigateToResource,
}: {
  resource: HelmOwnedResource
  releaseNamespace: string
  relatedCount: number
  onNavigateToResource?: NavigateToResource
}) {
  const canNavigate = Boolean(onNavigateToResource)
  const resourceLabel = `${resource.kind}/${resource.name}`
  const resourceTarget = resource.namespace ? `${resource.namespace}/${resource.name}` : resource.name
  const showNamespace = Boolean(resource.namespace && resource.namespace !== releaseNamespace)
  const resourceTooltip = `Open ${resource.kind} ${resourceTarget}`
  const showInlineReady = Boolean(resource.ready && !resource.summary)
  const openResource = () => {
    const group = apiVersionToGroup(resource.apiVersion)
    onNavigateToResource?.({
      kind: kindToPluralWithGroup(resource.kind, group),
      namespace: resource.namespace,
      name: resource.name,
      group,
    })
  }

  return (
    <div className="rounded-md bg-theme-well/50 p-2 text-xs">
      <div className="flex flex-wrap items-center gap-2">
        <span className="font-medium text-theme-text-secondary">Likely resource to inspect</span>
        {canNavigate ? (
          <Tooltip content={resourceTooltip}>
            <button
              type="button"
              onClick={openResource}
              aria-label={resourceTooltip}
              className={clsx(
                'badge-sm max-w-full min-w-0 transition-colors hover:brightness-95 focus:outline-none focus:ring-2 focus:ring-accent focus:ring-offset-1 focus:ring-offset-theme-base',
                getKindBadgeColor(resource.kind)
              )}
            >
              <span className="min-w-0 truncate">{resourceLabel}</span>
              <ExternalLink className="h-3 w-3 shrink-0 opacity-70" />
            </button>
          </Tooltip>
        ) : (
          <span className={clsx('badge-sm max-w-full min-w-0', getKindBadgeColor(resource.kind))}>
            <span className="min-w-0 truncate">{resourceLabel}</span>
          </span>
        )}
        {showNamespace && <span className="text-theme-text-tertiary">ns/{resource.namespace}</span>}
        {showInlineReady && <span className="font-mono text-theme-text-secondary">{resource.ready}</span>}
        {resource.status && (
          <span className={clsx('badge-sm', getResourceStatusColor(resource.status))}>{resource.status}</span>
        )}
      </div>
      {(resource.issue || resource.summary || resource.message || relatedCount > 0) && (
        <div className="mt-1 text-theme-text-tertiary">
          {[
            resource.issue || resource.summary || resource.message,
            relatedCount > 0 ? `${relatedCount} more affected resource${relatedCount === 1 ? '' : 's'} in Resources tab` : null,
          ]
            .filter(Boolean)
            .join(' - ')}
        </div>
      )}
    </div>
  )
}

function hookDiagnosticTone(diagnostic: HookDiagnostic): 'error' | 'warning' {
  return diagnostic.phase.toLowerCase() === 'failed' ? 'error' : 'warning'
}

function HookSignal({ diagnostic }: { diagnostic: HookDiagnostic }) {
  return (
    <div className="mt-2 rounded-md bg-theme-well/50 p-2 text-xs">
      <div className="font-medium text-theme-text-secondary">
        Hook signal: {formatHookRef(diagnostic)} is {diagnostic.phase}
      </div>
      <div className="mt-1 text-theme-text-tertiary">{diagnostic.message}</div>
      {diagnostic.evidence?.summary && (
        <div className="mt-1 text-theme-text-secondary">{diagnostic.evidence.summary}</div>
      )}
      {diagnostic.evidenceUnavailableReason && (
        <div className="mt-1 text-theme-text-tertiary">{diagnostic.evidenceUnavailableReason}</div>
      )}
    </div>
  )
}

function shouldShowOperationBanner(operation: HelmOperation): boolean {
  return operation.kind === 'upgrade_rolled_back' || operation.kind === 'rollback' || operation.status === 'failed' || operation.status === 'stuck_pending'
}

function operationTitle(operation: HelmOperation): string {
  switch (operation.kind) {
    case 'upgrade_rolled_back':
      return 'Helm rolled back after failed upgrade'
    case 'rollback':
      return 'Helm rollback applied'
    case 'pending':
      return 'Helm operation may be stuck'
    case 'upgrade_failed':
      return 'Helm upgrade failed'
    case 'release_failed':
      return 'Helm release failed'
    default:
      return 'Helm operation'
  }
}

function OperationRevisionChips({ operation }: { operation: HelmOperation }) {
  const chips: Array<{ key: string; label: string; className: string }> = []
  if (operation.failedRevision) {
    chips.push({ key: 'failed', label: `failed rev ${operation.failedRevision}`, className: SEVERITY_BADGE.error })
  }
  if (operation.rollbackRevision) {
    chips.push({ key: 'rollback', label: `rollback rev ${operation.rollbackRevision}`, className: SEVERITY_BADGE.warning })
  }
  if (operation.targetRevision) {
    chips.push({ key: 'target', label: `target rev ${operation.targetRevision}`, className: SEVERITY_BADGE.info })
  }
  if (!operation.failedRevision && !operation.rollbackRevision && operation.revision) {
    chips.push({ key: 'revision', label: `rev ${operation.revision}`, className: SEVERITY_BADGE.neutral })
  }
  if (chips.length === 0) {
    return null
  }
  return (
    <>
      {chips.map((chip) => (
        <span key={chip.key} className={clsx('badge-sm', chip.className)}>{chip.label}</span>
      ))}
    </>
  )
}

// Overview tab content
interface OverviewTabProps {
  release: {
    chart: string
    chartVersion: string
    appVersion: string
    revision: number
    updated: string
    description: string
    notes: string
    readme?: string
    dependencies?: ChartDependency[]
    lastOperation?: HelmOperation
  }
  onCopy: (text: string, key: string) => void
  copied: string | null
}

function OverviewTab({ release, onCopy, copied }: OverviewTabProps) {
  const showDescription = !!release.description && !isDuplicateOperationRawDescription(release.description, release.lastOperation)

  return (
    <div className="p-4 space-y-4">
      {/* Chart info */}
      <div className="bg-theme-elevated/30 rounded-lg p-4">
        <h3 className="text-sm font-medium text-theme-text-secondary mb-3">Chart Information</h3>
        <dl className="grid grid-cols-2 gap-3 text-sm">
          <div>
            <dt className="text-theme-text-tertiary">Chart</dt>
            <dd className="text-theme-text-primary font-medium">{release.chart}</dd>
          </div>
          <div>
            <dt className="text-theme-text-tertiary">Chart Version</dt>
            <dd className="text-theme-text-primary">{release.chartVersion}</dd>
          </div>
          <div>
            <dt className="text-theme-text-tertiary">App Version</dt>
            <dd className="text-theme-text-primary">{release.appVersion || '-'}</dd>
          </div>
          <div>
            <dt className="text-theme-text-tertiary">Revision</dt>
            <dd className="text-theme-text-primary">{release.revision}</dd>
          </div>
          <div className="col-span-2">
            <dt className="text-theme-text-tertiary">Updated</dt>
            <dd className="text-theme-text-primary">{formatDate(release.updated)}</dd>
          </div>
        </dl>
      </div>

      {/* Description */}
      {showDescription && (
        <div className="bg-theme-elevated/30 rounded-lg p-4">
          <h3 className="text-sm font-medium text-theme-text-secondary mb-2">Description</h3>
          <p className="text-sm text-theme-text-secondary">{release.description}</p>
        </div>
      )}

      {/* Notes */}
      {release.notes && (
        <HelmReleaseNotes notes={release.notes} copied={copied === 'notes'} onCopy={text => onCopy(text, 'notes')} />
      )}

      {/* Dependencies */}
      {release.dependencies && release.dependencies.length > 0 && (
        <div className="bg-theme-elevated/30 rounded-lg p-4">
          <div className="flex items-center gap-2 mb-3">
            <GitFork className="w-4 h-4 text-theme-text-secondary" />
            <h3 className="text-sm font-medium text-theme-text-secondary">Chart Dependencies</h3>
          </div>
          <div className="space-y-2">
            {release.dependencies.map((dep) => (
              <div key={dep.name} className="flex items-center justify-between bg-theme-well/50 rounded p-2 text-sm">
                <div className="flex items-center gap-2">
                  <span className="text-theme-text-primary font-medium">{dep.name}</span>
                  <span className="text-theme-text-tertiary">{dep.version}</span>
                </div>
                <div className="flex items-center gap-2">
                  {dep.condition && (
                    <span className="text-xs text-theme-text-tertiary">{dep.condition}</span>
                  )}
                  <span className={clsx(
                    'badge-sm',
                    dep.enabled
                      ? SEVERITY_BADGE.success
                      : SEVERITY_BADGE.neutral
                  )}>
                    {dep.enabled ? 'enabled' : 'disabled'}
                  </span>
                </div>
              </div>
            ))}
          </div>
        </div>
      )}

      {/* README */}
      {release.readme && (
        <div className="bg-theme-elevated/30 rounded-lg p-4">
          <div className="flex items-center justify-between mb-2">
            <div className="flex items-center gap-2">
              <BookOpen className="w-4 h-4 text-theme-text-secondary" />
              <h3 className="text-sm font-medium text-theme-text-secondary">Chart README</h3>
            </div>
            <button
              onClick={() => onCopy(release.readme!, 'readme')}
              className="flex items-center gap-1 px-2 py-1 text-xs text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-elevated rounded"
            >
              {copied === 'readme' ? <Check className="w-3.5 h-3.5 text-green-400" /> : <Copy className="w-3.5 h-3.5" />}
              Copy
            </button>
          </div>
          <div className="text-xs bg-theme-well/50 rounded p-3 max-h-96 overflow-auto">
            <Markdown allowImages>{release.readme}</Markdown>
          </div>
        </div>
      )}
    </div>
  )
}

function isDuplicateOperationRawDescription(description: string, operation?: HelmOperation): boolean {
  const desc = normalizeComparableText(description)
  const raw = normalizeComparableText(operation?.rawMessage || '')
  return desc !== '' && raw.includes(desc)
}

function normalizeComparableText(value: string): string {
  return value.trim().replace(/\s+/g, ' ')
}

// Hooks tab content
interface HooksTabProps {
  hooks: HelmHook[]
  hookDiagnostics: HookDiagnostic[]
}

function HooksTab({ hooks, hookDiagnostics }: HooksTabProps) {
  if (hooks.length === 0) {
    return (
      <div className="flex flex-col items-center justify-center h-48 text-theme-text-tertiary">
        <Anchor className="w-8 h-8 mb-2 opacity-50" />
        <p>No hooks defined for this release</p>
      </div>
    )
  }

  const getHookStatusColor = (status?: string) => {
    if (!status) return SEVERITY_BADGE.neutral
    switch (status.toLowerCase()) {
      case 'succeeded':
        return SEVERITY_BADGE.success
      case 'failed':
        return SEVERITY_BADGE.error
      case 'running':
        return SEVERITY_BADGE.info
      default:
        return SEVERITY_BADGE.neutral
    }
  }

  const getEventColor = (event: string) => {
    if (event.includes('delete')) return SEVERITY_BADGE.error
    if (event.includes('install')) return SEVERITY_BADGE.success
    if (event.includes('upgrade')) return SEVERITY_BADGE.info
    if (event.includes('rollback')) return SEVERITY_BADGE.warning
    return SEVERITY_BADGE.neutral
  }

  const diagnostics = new Map<string, HookDiagnostic>()
  for (const diagnostic of hookDiagnostics) {
    diagnostics.set(hookDiagnosticKey(diagnostic.namespace, diagnostic.kind, diagnostic.name), diagnostic)
    diagnostics.set(hookDiagnosticKey(undefined, diagnostic.kind, diagnostic.name), diagnostic)
  }

  return (
    <div className="p-4 space-y-3">
      {hooks.map((hook) => {
        const diagnostic = diagnostics.get(hookDiagnosticKey(hook.namespace, hook.kind, hook.name))
          || diagnostics.get(hookDiagnosticKey(undefined, hook.kind, hook.name))
        return (
        <div key={`${hook.namespace || '_'}:${hook.kind}:${hook.name}`} className="bg-theme-elevated/30 rounded-lg p-4">
          <div className="flex items-start justify-between gap-3 mb-2">
            <div className="min-w-0">
              <div className="flex flex-wrap items-center gap-2">
                <span className="break-all text-theme-text-primary font-medium">{hook.name}</span>
                <span className="badge-sm shrink-0 bg-theme-hover/50 text-theme-text-secondary">
                  {hook.kind}
                </span>
              </div>
              <div className="mt-1 flex flex-wrap gap-x-3 gap-y-1 text-xs text-theme-text-tertiary">
                {hook.namespace && <span className="break-all">Namespace: {hook.namespace}</span>}
                <span>Weight: {hook.weight}</span>
                {hook.path && <span className="break-all">Path: {hook.path}</span>}
              </div>
            </div>
            {hook.status && (
              <span className={clsx('badge', getHookStatusColor(hook.status))}>
                {hook.status}
              </span>
            )}
          </div>
          <div className="flex flex-wrap gap-1.5 mt-2">
            {hook.events.map((event) => (
              <span
                key={event}
                className={clsx('badge', getEventColor(event))}
              >
                {event}
              </span>
            ))}
          </div>
          {(hook.startedAt || hook.completedAt || hook.deletePolicies?.length || hook.outputLogPolicies?.length) && (
            <div className="mt-3 grid grid-cols-1 gap-2 text-xs text-theme-text-tertiary sm:grid-cols-2">
              {hook.startedAt && (
                <div>
                  <span className="text-theme-text-disabled">Started: </span>
                  <span>{formatDate(hook.startedAt)}</span>
                </div>
              )}
              {hook.completedAt && (
                <div>
                  <span className="text-theme-text-disabled">Completed: </span>
                  <span>{formatDate(hook.completedAt)}</span>
                </div>
              )}
              {hook.deletePolicies && hook.deletePolicies.length > 0 && (
                <div className="sm:col-span-2">
                  <span className="text-theme-text-disabled">Delete policies: </span>
                  <span>{hook.deletePolicies.join(', ')}</span>
                </div>
              )}
              {hook.outputLogPolicies && hook.outputLogPolicies.length > 0 && (
                <div className="sm:col-span-2">
                  <span className="text-theme-text-disabled">Output log policies: </span>
                  <span>{hook.outputLogPolicies.join(', ')}</span>
                </div>
              )}
            </div>
          )}
          {diagnostic && <HookDiagnosticEvidence diagnostic={diagnostic} />}
        </div>
        )
      })}
    </div>
  )
}

function hookDiagnosticKey(namespace: string | undefined, kind: string | undefined, name: string | undefined): string {
  return `${namespace || ''}/${(kind || '').toLowerCase()}/${name || ''}`
}

function formatHookRef(hook: Pick<HookDiagnostic, 'namespace' | 'kind' | 'name'>): string {
  return `${hook.namespace ? `${hook.namespace}/` : ''}${hook.name} (${hook.kind})`
}

function HookDiagnosticEvidence({ diagnostic }: { diagnostic: HookDiagnostic }) {
  const evidence = diagnostic.evidence

  return (
    <div className="mt-3 border-t border-theme-border/60 pt-3 text-xs">
      <div className="flex flex-wrap items-center gap-2">
        <span className="font-medium text-theme-text-secondary">Diagnostic evidence</span>
        <span className={clsx('badge-sm', diagnostic.phase.toLowerCase() === 'failed' ? SEVERITY_BADGE.error : SEVERITY_BADGE.warning)}>
          {diagnostic.phase}
        </span>
        {evidence?.summary && <span className="text-theme-text-tertiary">{evidence.summary}</span>}
      </div>
      <div className="mt-1 text-theme-text-tertiary">{diagnostic.message}</div>
      {diagnostic.evidenceUnavailableReason && (
        <div className="mt-1 text-theme-text-tertiary">{diagnostic.evidenceUnavailableReason}</div>
      )}
      {evidence && (
        <div className="mt-3 space-y-3">
          {evidence.jobs && evidence.jobs.length > 0 && (
            <div className="space-y-1">
              {evidence.jobs.map((job) => (
                <div key={`${job.namespace || ''}/${job.name}`} className="grid grid-cols-[80px_1fr] gap-2 rounded bg-theme-well/40 px-2 py-1">
                  <span className="text-theme-text-tertiary">Job</span>
                  <span className="min-w-0 text-theme-text-primary">
                    <span className="break-all font-medium">{job.namespace ? `${job.namespace}/` : ''}{job.name}</span>
                    {job.status && <span className="ml-2 text-theme-text-secondary">{job.status}</span>}
                    <span className="ml-2 text-theme-text-tertiary">
                      active {job.active || 0} · succeeded {job.succeeded || 0} · failed {job.failed || 0}
                    </span>
                  </span>
                  {job.conditions?.map((condition) => (
                    <span key={condition} className="col-start-2 text-theme-text-tertiary">{condition}</span>
                  ))}
                </div>
              ))}
            </div>
          )}

          {evidence.pods && evidence.pods.length > 0 && (
            <div className="space-y-1">
              {evidence.pods.map((pod) => (
                <div key={`${pod.namespace || ''}/${pod.name}`} className="grid grid-cols-[80px_1fr] gap-2 rounded bg-theme-well/40 px-2 py-1">
                  <span className="text-theme-text-tertiary">Pod</span>
                  <span className="min-w-0 text-theme-text-primary">
                    <span className="break-all font-medium">{pod.namespace ? `${pod.namespace}/` : ''}{pod.name}</span>
                    {pod.phase && <span className="ml-2 text-theme-text-secondary">{pod.phase}</span>}
                    {pod.ready && <span className="ml-2 text-theme-text-tertiary">{pod.ready} ready</span>}
                    {Boolean(pod.restartCount) && <span className="ml-2 text-theme-text-tertiary">{pod.restartCount} restarts</span>}
                  </span>
                  {(pod.reason || pod.message) && (
                    <span className="col-start-2 text-theme-text-tertiary">
                      {pod.reason && <span className="font-medium">{pod.reason}: </span>}
                      {pod.message}
                    </span>
                  )}
                </div>
              ))}
            </div>
          )}

          {evidence.events && evidence.events.length > 0 && (
            <div className="space-y-1">
              {evidence.events.map((event, index) => (
                <div key={`${event.involvedKind}/${event.involvedName}/${event.reason || index}`} className="grid grid-cols-[80px_1fr] gap-2 rounded bg-theme-well/40 px-2 py-1">
                  <span className="text-theme-text-tertiary">Event</span>
                  <span className="min-w-0 text-theme-text-primary">
                    <span className={clsx('badge-sm mr-2', event.type === 'Warning' ? SEVERITY_BADGE.warning : SEVERITY_BADGE.neutral)}>
                      {event.type || 'Event'}
                    </span>
                    <span className="font-medium">{event.reason || 'Unknown'}</span>
                    <span className="ml-2 break-all text-theme-text-tertiary">{event.involvedKind}/{event.involvedName}</span>
                  </span>
                  {event.message && <span className="col-start-2 text-theme-text-tertiary">{event.message}</span>}
                </div>
              ))}
            </div>
          )}

          {evidence.logs && evidence.logs.length > 0 && (
            <div className="space-y-2">
              {evidence.logs.map((log, index) => (
                <HookLogEvidenceBlock key={`${log.pod}/${log.container}/${log.previous ? 'previous' : 'current'}/${index}`} log={log} />
              ))}
            </div>
          )}

          {evidence.errors && evidence.errors.length > 0 && (
            <div className="space-y-1 text-theme-text-tertiary">
              {evidence.errors.map((error) => (
                <div key={error}>Evidence read error: {error}</div>
              ))}
            </div>
          )}
        </div>
      )}
    </div>
  )
}

function HookLogEvidenceBlock({ log }: { log: HookLogEvidence }) {
  const visibleLines = (log.lines || []).slice(0, 8)

  return (
    <div className="rounded bg-theme-well/40 px-2 py-2">
      <div className="mb-1 flex flex-wrap items-center gap-2 text-theme-text-secondary">
        <span className="font-medium">Logs</span>
        <span className="break-all">{log.pod}/{log.container}</span>
        {log.previous && <span className="badge-sm bg-theme-hover/50 text-theme-text-secondary">previous</span>}
        {log.fallback && <span className="text-theme-text-tertiary">fallback tail</span>}
      </div>
      {log.error ? (
        <div className="text-theme-text-tertiary">{log.error}</div>
      ) : (
        <>
          <pre className="max-h-44 overflow-auto whitespace-pre-wrap rounded bg-theme-well px-2 py-1 font-mono text-[11px] leading-5 text-theme-text-secondary">
            {visibleLines.join('\n')}
          </pre>
          {log.lines && log.lines.length > visibleLines.length && (
            <div className="mt-1 text-theme-text-tertiary">+{log.lines.length - visibleLines.length} more lines in API response</div>
          )}
        </>
      )}
    </div>
  )
}
