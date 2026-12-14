/*
Copyright 2026 The Operating System Manager contributors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	// OperatingSystemProfileExtensionResourceName represents "Resource" defined in Kubernetes
	OperatingSystemProfileExtensionResourceName = "operatingsystemprofileextensions"

	// OperatingSystemProfileExtensionKindName represents "Kind" defined in Kubernetes
	OperatingSystemProfileExtensionKindName = "OperatingSystemProfileExtension"

	// PhaseBootstrap places content into the bootstrapConfig of the generated OSP.
	PhaseBootstrap = "bootstrap"
	// PhaseProvisioning places content into the provisioningConfig of the generated OSP.
	PhaseProvisioning = "provisioning"

	// ExtensionConditionReady reports whether the generated OSP reflects the current extension and base.
	ExtensionConditionReady = "Ready"

	// ExtensionReasonGenerated: the generated OSP is up to date. The other reasons explain Ready=False.
	ExtensionReasonGenerated         = "Generated"
	ExtensionReasonBaseNotFound      = "BaseNotFound"
	ExtensionReasonHookUnitNotFound  = "HookUnitNotFound"
	ExtensionReasonHookPointNotFound = "HookPointNotFound"
	ExtensionReasonCollisionWithBase = "CollisionWithBase"
	ExtensionReasonNameConflict      = "NameConflict"
	ExtensionReasonInUse             = "InUse"
	ExtensionReasonInvalidProfile    = "InvalidProfile"
	ExtensionReasonUnsupportedBase   = "UnsupportedBase"
)

//+genclient
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:resource:shortName=ospe
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="BASE",type=string,JSONPath=`.spec.baseRef.name`
// +kubebuilder:printcolumn:name="GENERATED",type=string,JSONPath=`.status.generatedProfile`
// +kubebuilder:printcolumn:name="VERSION",type=string,JSONPath=`.status.generatedVersion`
// +kubebuilder:printcolumn:name="READY",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="AGE",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:validation:XValidation:rule="size(self.metadata.name) <= 58",message="name must be at most 58 characters so that the generated OSP name ospe-<name> fits 63"

// OperatingSystemProfileExtension adds files, units and hooks to a base OperatingSystemProfile.
// OSM generates the OperatingSystemProfile ospe-<name> in the same namespace from the base and the extension.
type OperatingSystemProfileExtension struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec OperatingSystemProfileExtensionSpec `json:"spec"`
	// +optional
	Status OperatingSystemProfileExtensionStatus `json:"status,omitempty"`
}

// OperatingSystemProfileExtensionSpec is the desired content added to the base OSP.
type OperatingSystemProfileExtensionSpec struct {
	// BaseRef is the OperatingSystemProfile to extend, in the namespace of the extension.
	// OSM only acts on extensions in the namespace it manages its OSPs in.
	// Only default OSPs created by OSM that carry the hook call sites can be extended.
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="baseRef is immutable"
	// +kubebuilder:validation:XValidation:rule="self.name in ['osp-amzn2', 'osp-flatcar', 'osp-rhel', 'osp-rockylinux', 'osp-ubuntu']",message="baseRef.name must be a default OSP: osp-amzn2, osp-flatcar, osp-rhel, osp-rockylinux or osp-ubuntu"
	BaseRef corev1.LocalObjectReference `json:"baseRef"`

	// Files are added to the given phase. A path that exists in the base is an error.
	// +optional
	// +listType=map
	// +listMapKey=path
	// +kubebuilder:validation:XValidation:rule="self.all(f, !(f.path in ['/usr/local/share/ca-certificates/custom.crt', '/etc/pki/ca-trust/source/anchors/custom.crt', '/etc/ssl/certs/custom.pem', '/etc/pki/ca-trust/source/whitelist/custom.crt', '/opt/bin/ospe-run', '/etc/systemd/system/kubelet.service.d/99-ospe-hooks.conf']) && !f.path.startsWith('/opt/ospe/'))",message="path is reserved for OSM"
	Files []ExtensionFile `json:"files,omitempty"`

	// Units are added as systemd units to the given phase. A name that exists in the base is an error.
	// +optional
	// +listType=map
	// +listMapKey=name
	Units []ExtensionUnit `json:"units,omitempty"`

	// Hooks run commands at fixed points of the node's first boot, and on every kubelet start.
	// +optional
	Hooks *Hooks `json:"hooks,omitempty"`
}

// ExtensionFile is a file added to one phase of the generated OSP.
// +kubebuilder:validation:XValidation:rule="has(self.content) && has(self.content.inline)",message="content.inline is required"
type ExtensionFile struct {
	File `json:",inline"`

	// Phase selects bootstrapConfig or provisioningConfig of the generated OSP.
	// +optional
	// +kubebuilder:validation:Enum=bootstrap;provisioning
	// +kubebuilder:default=provisioning
	Phase string `json:"phase,omitempty"`
}

// ExtensionUnit is a systemd unit added to one phase of the generated OSP.
type ExtensionUnit struct {
	Unit `json:",inline"`

	// Phase selects bootstrapConfig or provisioningConfig of the generated OSP.
	// +optional
	// +kubebuilder:validation:Enum=bootstrap;provisioning
	// +kubebuilder:default=provisioning
	Phase string `json:"phase,omitempty"`
}

// Hooks holds one optional hook per hook point.
type Hooks struct {
	// PreBootstrap runs once in /opt/bin/bootstrap, right after the proxy step.
	// +optional
	PreBootstrap *Hook `json:"preBootstrap,omitempty"`
	// PreProvisioning runs once at the start of /opt/bin/setup.
	// +optional
	PreProvisioning *Hook `json:"preProvisioning,omitempty"`
	// AfterPackages runs once after the OS packages are installed.
	// +optional
	AfterPackages *Hook `json:"afterPackages,omitempty"`
	// AfterContainerRuntime runs once after the container runtime is running.
	// +optional
	AfterContainerRuntime *Hook `json:"afterContainerRuntime,omitempty"`
	// BeforeKubeletStart runs once right before the kubelet is enabled and started.
	// +optional
	BeforeKubeletStart *Hook `json:"beforeKubeletStart,omitempty"`
	// PostProvisioning runs once after the kubelet started, at the end of /opt/bin/setup.
	// +optional
	PostProvisioning *Hook `json:"postProvisioning,omitempty"`
	// PreKubelet runs on every kubelet start, after the base's own ExecStartPre steps. It counts against the
	// kubelet's 90 s start timeout, so its timeout is capped at 30 s and failures are retried by systemd.
	// +optional
	// +kubebuilder:validation:XValidation:rule="!has(self.timeoutSeconds) || self.timeoutSeconds <= 30",message="preKubelet timeoutSeconds must be at most 30"
	PreKubelet *Hook `json:"preKubelet,omitempty"`
}

// Hook is a list of shell commands run as one bash script with set -xeuo pipefail.
type Hook struct {
	// Commands are the lines of the hook script.
	// +kubebuilder:validation:MinItems=1
	Commands []string `json:"commands"`

	// TimeoutSeconds bounds the hook. Default 300 (max 3600); for preKubelet default 10 (max 60).
	// Defaults are applied when rendering, because they differ per hook point.
	// +optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=3600
	TimeoutSeconds *int32 `json:"timeoutSeconds,omitempty"`
}

// OperatingSystemProfileExtensionStatus is the observed state of the generated OSP.
type OperatingSystemProfileExtensionStatus struct {
	// ObservedGeneration is the extension generation the status reflects.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// BaseVersion is the spec.version of the base OSP the generated OSP was rendered from.
	// +optional
	BaseVersion string `json:"baseVersion,omitempty"`
	// GeneratedProfile is the name of the generated OSP.
	// +optional
	GeneratedProfile string `json:"generatedProfile,omitempty"`
	// GeneratedVersion is the spec.version of the generated OSP.
	// +optional
	GeneratedVersion string `json:"generatedVersion,omitempty"`
	// Conditions holds the Ready condition.
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

// OperatingSystemProfileExtensionList is a list of OperatingSystemProfileExtensions
type OperatingSystemProfileExtensionList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`

	Items []OperatingSystemProfileExtension `json:"items"`
}
