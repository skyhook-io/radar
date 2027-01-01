import { useEffect, useRef } from 'react'
import { AlertBanner } from '@skyhook-io/k8s-ui/components/ui/drawer-components'
import { uninstallErrorTitle, UninstallUnconfirmedError, useHelmUninstall } from '../../api/client'
import type { SelectedHelmRelease } from '../../types'
import { ConfirmDialog } from '../ui/ConfirmDialog'

interface HelmUninstallDialogProps {
  release: SelectedHelmRelease
  storageNamespace: string
  /** False once Radar can no longer read the release as this user. */
  canUninstall: boolean
  open: boolean
  onClose: () => void
  onUninstalled: () => void
}

/** Key it by release: an uninstall still running must not report on another one. */
export function HelmUninstallDialog({ release, storageNamespace, canUninstall, open, onClose, onUninstalled }: HelmUninstallDialogProps) {
  const { mutate, reset, error, isPending } = useHelmUninstall()
  const shown = useRef(false)
  useEffect(() => {
    shown.current = open
    return () => { shown.current = false }
  }, [open])

  return (
    <ConfirmDialog
      open={open}
      onClose={() => {
        reset()
        onClose()
      }}
      onConfirm={() => mutate(
        { namespace: storageNamespace, name: release.name, isErrorShownInline: () => shown.current },
        { onSuccess: onUninstalled },
      )}
      title="Uninstall Release"
      message={`Are you sure you want to uninstall "${release.name}"?`}
      details={`This will remove the Helm release and all associated Kubernetes resources from the "${release.namespace}" namespace. This action cannot be undone.`}
      confirmLabel="Uninstall"
      variant="danger"
      isLoading={isPending}
      confirmDisabled={!canUninstall || error instanceof UninstallUnconfirmedError}
      className="flex max-h-[85vh] max-w-md flex-col"
    >
      {error && (
        <div role="alert">
          <AlertBanner
            className="mb-0"
            variant="error"
            title={uninstallErrorTitle(error)}
            message={<span className="whitespace-pre-line [overflow-wrap:anywhere]">{error.message}</span>}
          />
        </div>
      )}
    </ConfirmDialog>
  )
}
