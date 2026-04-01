package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// AutoHealPolicySpec 定义期望状态
type AutoHealPolicySpec struct {
	// 选择哪些命名空间下的 Pod
	// +kubebuilder:validation:Required
	NamespaceSelector NamespaceSelector `json:"namespaceSelector"`

	// 选择哪些 Pod（标签选择器）
	// +kubebuilder:validation:Required
	PodSelector metav1.LabelSelector `json:"podSelector"`

	// 触发条件列表
	Conditions []Condition `json:"conditions"`

	// 修复动作：restart, ignore
	// +kubebuilder:validation:Enum=restart;ignore
	Action string `json:"action"`

	// 可选：使用的大模型名称（默认 qwen:0.5b）
	// +optional
	Model string `json:"model,omitempty"`

	// 可选：是否启用大模型分析（默认 true）
	// +optional
	EnableLLMAnalysis bool `json:"enableLLMAnalysis,omitempty"`
}

// PodHealRecord 记录某个 Pod 的修复历史
type PodHealRecord struct {
    // Pod 名称
    PodName string `json:"podName"`
    // 命名空间
    Namespace string `json:"namespace"`
    // 最后一次修复时间
    LastHealTime metav1.Time `json:"lastHealTime"`
    // 修复次数
    HealCount int `json:"healCount"`
}

// NamespaceSelector 定义命名空间选择方式（名字列表或标签）
type NamespaceSelector struct {
	// 直接指定命名空间名称列表
	// +optional
	MatchNames []string `json:"matchNames,omitempty"`

	// 通过标签选择命名空间
	// +optional
	MatchLabels map[string]string `json:"matchLabels,omitempty"`
}

// Condition 定义触发自愈的条件
type Condition struct {
	// 故障类型，例如 CrashLoopBackOff, ImagePullBackOff, OOMKilled
	Type string `json:"type"`

	// 触发阈值（同一 Pod 连续出现该故障的次数，默认 1）
	// +optional
	Threshold int `json:"threshold,omitempty"`
}

// AutoHealPolicyStatus 定义实际状态
type AutoHealPolicyStatus struct {
	// 最近一次修复时间
	LastHealTime *metav1.Time `json:"lastHealTime,omitempty"`

	// 最近修复的 Pod 名称
	LastHealedPod string `json:"lastHealedPod,omitempty"`

	// 最近修复的结果信息
	Message string `json:"message,omitempty"`
        // +optional
        HealHistory []PodHealRecord `json:"healHistory,omitempty"`
	// 记录每个条件的最后观测情况（可选）
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Action",type=string,JSONPath=`.spec.action`
// +kubebuilder:printcolumn:name="Last Healed",type=date,JSONPath=`.status.lastHealTime`
// +kubebuilder:printcolumn:name="Message",type=string,JSONPath=`.status.message`

// AutoHealPolicy is the Schema for the autohealpolicies API
type AutoHealPolicy struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   AutoHealPolicySpec   `json:"spec,omitempty"`
	Status AutoHealPolicyStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// AutoHealPolicyList contains a list of AutoHealPolicy
type AutoHealPolicyList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []AutoHealPolicy `json:"items"`
}

func init() {
	SchemeBuilder.Register(&AutoHealPolicy{}, &AutoHealPolicyList{})
}
