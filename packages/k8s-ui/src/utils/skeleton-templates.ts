// Starter manifests for the Create dialog, keyed by "<group>/<Kind>" because
// kinds repeat across groups. metadata.namespace is rewritten to the namespace
// being created in; cluster-scoped kinds carry none.
// The Create dialog refuses a starter whose <placeholder> is still there.
// `make check-starters` dry-runs every one against a cluster.
export const skeletonTemplates: Record<string, string> = {
  '/Pod': `apiVersion: v1
kind: Pod
metadata:
  name: my-pod
  namespace: default
spec:
  containers:
    - name: app
      image: nginx:latest
      ports:
        - containerPort: 80`,

  'apps/Deployment': `apiVersion: apps/v1
kind: Deployment
metadata:
  name: my-deployment
  namespace: default
spec:
  replicas: 1
  selector:
    matchLabels:
      app: my-deployment
  template:
    metadata:
      labels:
        app: my-deployment
    spec:
      containers:
        - name: app
          image: nginx:latest
          ports:
            - containerPort: 80
          resources:
            requests:
              cpu: 100m
              memory: 128Mi`,

  '/Service': `apiVersion: v1
kind: Service
metadata:
  name: my-service
  namespace: default
spec:
  selector:
    app: <app-to-expose>
  ports:
    - port: 80
      targetPort: 80
  type: ClusterIP`,

  'discovery.k8s.io/EndpointSlice': `apiVersion: discovery.k8s.io/v1
kind: EndpointSlice
metadata:
  name: my-service-1
  namespace: default
  labels:
    kubernetes.io/service-name: <service-name>
addressType: IPv4
ports:
  - name: http
    protocol: TCP
    port: 80
endpoints:
  - addresses:
      - <endpoint-ip>
    conditions:
      ready: true
      serving: true`,

  '/ConfigMap': `apiVersion: v1
kind: ConfigMap
metadata:
  name: my-configmap
  namespace: default
data:
  key: value`,

  '/Secret': `apiVersion: v1
kind: Secret
metadata:
  name: my-secret
  namespace: default
type: Opaque
stringData:
  key: value`,

  '/Namespace': `apiVersion: v1
kind: Namespace
metadata:
  name: my-namespace`,

  'batch/Job': `apiVersion: batch/v1
kind: Job
metadata:
  name: my-job
  namespace: default
spec:
  template:
    spec:
      containers:
        - name: job
          image: busybox:latest
          command: ["echo", "hello"]
      restartPolicy: Never
  backoffLimit: 3`,

  'batch/CronJob': `apiVersion: batch/v1
kind: CronJob
metadata:
  name: my-cronjob
  namespace: default
spec:
  schedule: "*/5 * * * *"
  jobTemplate:
    spec:
      template:
        spec:
          containers:
            - name: job
              image: busybox:latest
              command: ["echo", "hello"]
          restartPolicy: Never`,

  'networking.k8s.io/Ingress': `apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: my-ingress
  namespace: default
spec:
  rules:
    - host: <hostname>
      http:
        paths:
          - path: /
            pathType: Prefix
            backend:
              service:
                name: <service-name>
                port:
                  number: 80`,

  '/PersistentVolumeClaim': `apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: my-pvc
  namespace: default
spec:
  accessModes:
    - ReadWriteOnce
  resources:
    requests:
      storage: 1Gi`,

  '/ServiceAccount': `apiVersion: v1
kind: ServiceAccount
metadata:
  name: my-service-account
  namespace: default`,

  'apps/StatefulSet': `apiVersion: apps/v1
kind: StatefulSet
metadata:
  name: my-statefulset
  namespace: default
spec:
  replicas: 1
  selector:
    matchLabels:
      app: my-statefulset
  serviceName: my-statefulset
  template:
    metadata:
      labels:
        app: my-statefulset
    spec:
      containers:
        - name: app
          image: nginx:latest
          ports:
            - containerPort: 80`,

  'apps/DaemonSet': `apiVersion: apps/v1
kind: DaemonSet
metadata:
  name: my-daemonset
  namespace: default
spec:
  selector:
    matchLabels:
      app: my-daemonset
  template:
    metadata:
      labels:
        app: my-daemonset
    spec:
      containers:
        - name: app
          image: nginx:latest`,

  'rbac.authorization.k8s.io/Role': `apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: my-role
  namespace: default
rules:
  - apiGroups: [""]
    resources: ["pods", "pods/log"]
    verbs: ["get", "list", "watch"]`,

  'rbac.authorization.k8s.io/RoleBinding': `apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: my-rolebinding
  namespace: default
roleRef:
  apiGroup: rbac.authorization.k8s.io
  # Or ClusterRole: a RoleBinding grants it in this namespace only.
  kind: Role
  name: <role-name>
subjects:
  - kind: ServiceAccount
    name: <service-account-name>
    namespace: <service-account-namespace>`,

  'rbac.authorization.k8s.io/ClusterRole': `apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: my-clusterrole
rules:
  - apiGroups: [""]
    resources: ["pods", "pods/log"]
    verbs: ["get", "list", "watch"]`,

  'rbac.authorization.k8s.io/ClusterRoleBinding': `apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: my-clusterrolebinding
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: <cluster-role-name>
subjects:
  - kind: ServiceAccount
    name: <service-account-name>
    namespace: <service-account-namespace>`,

  'networking.k8s.io/NetworkPolicy': `apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: my-networkpolicy
  namespace: default
spec:
  podSelector:
    matchLabels:
      app: <app-to-protect>
  policyTypes:
    - Ingress
  ingress:
    - from:
        - podSelector:
            matchLabels:
              app: <app-to-allow>
      ports:
        - protocol: TCP
          port: 80`,

  'autoscaling/HorizontalPodAutoscaler': `apiVersion: autoscaling/v2
kind: HorizontalPodAutoscaler
metadata:
  name: my-hpa
  namespace: default
spec:
  scaleTargetRef:
    apiVersion: apps/v1
    kind: Deployment
    name: <deployment-name>
  minReplicas: 1
  maxReplicas: 5
  metrics:
    - type: Resource
      resource:
        name: cpu
        target:
          type: Utilization
          averageUtilization: 80`,

  '/PersistentVolume': `apiVersion: v1
kind: PersistentVolume
metadata:
  name: my-pv
spec:
  capacity:
    storage: 1Gi
  accessModes:
    - ReadWriteMany
  persistentVolumeReclaimPolicy: Retain
  nfs:
    server: <nfs-server>
    path: /<exported-path>`,

  'velero.io/Backup': `apiVersion: velero.io/v1
kind: Backup
metadata:
  name: my-backup
  namespace: <velero-installation-namespace>
spec:
  # Namespaces to back up. "*", or leaving this out, backs up every one.
  includedNamespaces:
    - <namespace-to-back-up>`,

  'velero.io/Schedule': `apiVersion: velero.io/v1
kind: Schedule
metadata:
  name: my-schedule
  namespace: <velero-installation-namespace>
spec:
  schedule: "0 3 * * *"
  template:
    # Namespaces to back up. "*", or leaving this out, backs up every one.
    includedNamespaces:
      - <namespace-to-back-up>`,

  'velero.io/Restore': `apiVersion: velero.io/v1
kind: Restore
metadata:
  name: my-restore
  namespace: <velero-installation-namespace>
spec:
  backupName: <backup-to-restore>
  # Namespaces to restore. "*", or leaving this out, restores every one in the backup.
  includedNamespaces:
    - <namespace-to-restore>`,

  'kubevirt.io/VirtualMachine': `apiVersion: kubevirt.io/v1
kind: VirtualMachine
metadata:
  name: my-vm
  namespace: default
spec:
  runStrategy: Halted
  template:
    spec:
      domain:
        cpu:
          cores: 1
        memory:
          guest: 1Gi
        devices:
          disks:
            - name: root
              disk:
                bus: virtio
          interfaces:
            - name: default
              masquerade: {}
      networks:
        - name: default
          pod: {}
      volumes:
        - name: root
          containerDisk:
            image: <container-disk-image>`,

  'postgresql.cnpg.io/Cluster': `apiVersion: postgresql.cnpg.io/v1
kind: Cluster
metadata:
  name: my-cluster
  namespace: default
spec:
  instances: 3
  storage:
    size: 1Gi`,

  'postgresql.cnpg.io/Backup': `apiVersion: postgresql.cnpg.io/v1
kind: Backup
metadata:
  name: my-backup
  namespace: default
spec:
  cluster:
    name: <cluster-name>
  # barmanObjectStore, volumeSnapshot or plugin, as the Cluster is set up.
  method: <backup-method>
  # plugin also needs the plugin's name, such as Barman Cloud's:
  # pluginConfiguration:
  #   name: barman-cloud.cloudnative-pg.io`,

  'postgresql.cnpg.io/ScheduledBackup': `apiVersion: postgresql.cnpg.io/v1
kind: ScheduledBackup
metadata:
  name: my-scheduledbackup
  namespace: default
spec:
  # Six fields: the first is seconds.
  schedule: "0 0 3 * * *"
  cluster:
    name: <cluster-name>
  # barmanObjectStore, volumeSnapshot or plugin, as the Cluster is set up.
  method: <backup-method>
  # plugin also needs the plugin's name, such as Barman Cloud's:
  # pluginConfiguration:
  #   name: barman-cloud.cloudnative-pg.io`,

  'postgresql.cnpg.io/Pooler': `apiVersion: postgresql.cnpg.io/v1
kind: Pooler
metadata:
  name: my-pooler
  namespace: default
spec:
  cluster:
    name: <cluster-name>
  type: rw
  instances: 1
  pgbouncer:
    poolMode: session`,

  'postgresql.cnpg.io/Database': `apiVersion: postgresql.cnpg.io/v1
kind: Database
metadata:
  name: my-database
  namespace: default
spec:
  cluster:
    name: <cluster-name>
  # The database and its owning role, as PostgreSQL names them.
  name: <database-name>
  owner: <database-owner>`,
}
