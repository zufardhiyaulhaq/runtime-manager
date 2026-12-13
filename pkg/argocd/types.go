// Package argocd holds the subset of ArgoCD API types runtime-manager uses.
// They are hand-written JSON mirrors; the argo-cd Go module is not imported.
package argocd

import (
	"encoding/json"
	"time"
)

// Cluster is an ArgoCD cluster record.
type Cluster struct {
	Name   string        `json:"name"`
	Server string        `json:"server"`
	Config ClusterConfig `json:"config"`
	Info   ClusterInfo   `json:"info,omitempty"`
	// Labels are the record's own labels. Only adopt reads them; onboard
	// never sets them.
	Labels map[string]string `json:"labels,omitempty"`
}

// ClusterConfig is how ArgoCD logs in to the cluster.
type ClusterConfig struct {
	BearerToken        string          `json:"bearerToken,omitempty"`
	TLSClientConfig    TLSClientConfig `json:"tlsClientConfig"`
	ExecProviderConfig json.RawMessage `json:"execProviderConfig,omitempty"`
	AWSAuthConfig      json.RawMessage `json:"awsAuthConfig,omitempty"`
	ProxyURL           string          `json:"proxyUrl,omitempty"`
}

// ExecProviderConfig makes ArgoCD run a command to get a cluster credential.
// The JSON keys are ArgoCD's own.
type ExecProviderConfig struct {
	Command     string            `json:"command,omitempty"`
	Args        []string          `json:"args,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
	APIVersion  string            `json:"apiVersion,omitempty"`
	InstallHint string            `json:"installHint,omitempty"`
}

// AWSAuthConfig makes ArgoCD get an AWS IAM token for an EKS cluster.
type AWSAuthConfig struct {
	ClusterName string `json:"clusterName,omitempty"`
	RoleARN     string `json:"roleARN,omitempty"`
	Profile     string `json:"profile,omitempty"`
}

// TLSClientConfig holds PEM data; JSON carries it as base64.
type TLSClientConfig struct {
	Insecure   bool   `json:"insecure"`
	ServerName string `json:"serverName,omitempty"`
	CAData     []byte `json:"caData,omitempty"`
	CertData   []byte `json:"certData,omitempty"`
	KeyData    []byte `json:"keyData,omitempty"`
}

// ClusterInfo is what ArgoCD reports about a cluster.
type ClusterInfo struct {
	ServerVersion   string          `json:"serverVersion,omitempty"`
	ConnectionState ConnectionState `json:"connectionState,omitempty"`
}

// ConnectionState is ArgoCD's view of the connection.
type ConnectionState struct {
	Status  string `json:"status,omitempty"`
	Message string `json:"message,omitempty"`
}

// ObjectMeta is the Kubernetes metadata subset.
type ObjectMeta struct {
	Name            string            `json:"name"`
	Namespace       string            `json:"namespace,omitempty"`
	Labels          map[string]string `json:"labels,omitempty"`
	Annotations     map[string]string `json:"annotations,omitempty"`
	ResourceVersion string            `json:"resourceVersion,omitempty"`
	// DeletionTimestamp is set while the object is being deleted. A cascade
	// delete keeps an Application, with this set, until its finalizer has
	// deleted the Application's objects.
	DeletionTimestamp *time.Time `json:"deletionTimestamp,omitempty"`
}

// AppProject is an ArgoCD project.
type AppProject struct {
	Metadata ObjectMeta     `json:"metadata"`
	Spec     AppProjectSpec `json:"spec"`
}

// AppProjectSpec limits what Applications in the project may do.
type AppProjectSpec struct {
	Description              string        `json:"description,omitempty"`
	SourceRepos              []string      `json:"sourceRepos"`
	Destinations             []Destination `json:"destinations"`
	ClusterResourceWhitelist []GroupKind   `json:"clusterResourceWhitelist,omitempty"`
}

// GroupKind names a resource kind.
type GroupKind struct {
	Group string `json:"group"`
	Kind  string `json:"kind"`
}

// Destination is a target cluster and namespace. runtime-manager sets Name only.
type Destination struct {
	Name      string `json:"name,omitempty"`
	Server    string `json:"server,omitempty"`
	Namespace string `json:"namespace,omitempty"`
}

// Application is an ArgoCD Application.
type Application struct {
	Metadata ObjectMeta        `json:"metadata"`
	Spec     ApplicationSpec   `json:"spec"`
	Status   ApplicationStatus `json:"status,omitempty"`
}

// ApplicationSpec is the desired state of an Application.
type ApplicationSpec struct {
	Project           string           `json:"project"`
	Destination       Destination      `json:"destination"`
	Source            Source           `json:"source"`
	SyncPolicy        *SyncPolicy      `json:"syncPolicy,omitempty"`
	IgnoreDifferences []map[string]any `json:"ignoreDifferences,omitempty"`
}

// Source is a Helm chart source.
type Source struct {
	RepoURL        string `json:"repoURL"`
	Chart          string `json:"chart,omitempty"`
	TargetRevision string `json:"targetRevision"`
	Helm           *Helm  `json:"helm,omitempty"`
}

// Helm holds Helm parameters.
type Helm struct {
	ReleaseName  string         `json:"releaseName,omitempty"`
	ValuesObject map[string]any `json:"valuesObject,omitempty"`
}

// SyncPolicy controls automated sync.
type SyncPolicy struct {
	Automated   *Automated `json:"automated,omitempty"`
	SyncOptions []string   `json:"syncOptions,omitempty"`
}

// Automated sync settings.
type Automated struct {
	Prune    bool `json:"prune"`
	SelfHeal bool `json:"selfHeal"`
}

// ApplicationStatus is what ArgoCD reports.
type ApplicationStatus struct {
	Sync           SyncStatus      `json:"sync,omitempty"`
	Health         HealthStatus    `json:"health,omitempty"`
	OperationState *OperationState `json:"operationState,omitempty"`
	Conditions     []Condition     `json:"conditions,omitempty"`
}

// Condition is a problem ArgoCD reports about an Application, such as
// SharedResourceWarning when another Application tracks the same object.
type Condition struct {
	Type    string `json:"type"`
	Message string `json:"message,omitempty"`
}

// SyncStatus says whether live state equals the source ComparedTo.
type SyncStatus struct {
	Status     string     `json:"status,omitempty"`
	ComparedTo ComparedTo `json:"comparedTo,omitempty"`
}

// ComparedTo is the source ArgoCD compared the live state with.
type ComparedTo struct {
	Source      Source      `json:"source,omitempty"`
	Destination Destination `json:"destination,omitempty"`
}

// HealthStatus is the aggregated health.
type HealthStatus struct {
	Status  string `json:"status,omitempty"`
	Message string `json:"message,omitempty"`
}

// OperationState is the last sync operation.
type OperationState struct {
	Phase   string `json:"phase,omitempty"`
	Message string `json:"message,omitempty"`
}

// ResourceDiff is one object of an Application as the managed-resources call
// returns it. The states are JSON documents sent as strings; a missing live
// object has the state "null".
type ResourceDiff struct {
	Group               string `json:"group,omitempty"`
	Kind                string `json:"kind"`
	Namespace           string `json:"namespace,omitempty"`
	Name                string `json:"name"`
	NormalizedLiveState string `json:"normalizedLiveState,omitempty"`
	PredictedLiveState  string `json:"predictedLiveState,omitempty"`
	TargetState         string `json:"targetState,omitempty"`
	LiveState           string `json:"liveState,omitempty"`
	Modified            bool   `json:"modified,omitempty"`
}
