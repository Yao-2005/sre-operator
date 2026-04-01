// +kubebuilder:rbac:groups=aiops.yao.io,resources=autohealpolicies,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=aiops.yao.io,resources=autohealpolicies/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=aiops.yao.io,resources=autohealpolicies/finalizers,verbs=update
// +kubebuilder:rbac:groups=core,resources=pods,verbs=get;list;watch;delete
// +kubebuilder:rbac:groups=core,resources=pods/log,verbs=get
// +kubebuilder:rbac:groups=core,resources=events,verbs=get;list

/*
Copyright 2026.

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

package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	aiopsv1alpha1 "github.com/Yao-2005/sre-operator/api/v1alpha1"
)

const (
    // 冷却时间，同一个 Pod 在冷却期内不会再次被重启
    cooldownDuration = 5 * time.Minute
)

// AutoHealPolicyReconciler reconciles a AutoHealPolicy object
type AutoHealPolicyReconciler struct {
	client.Client
	Scheme        *runtime.Scheme
	K8sClient     *kubernetes.Clientset // 用于直接操作 Pod 的客户端
	OllamaURL     string                // Ollama 服务地址
	PrometheusURL string                // Prometheus 地址（可选）
}

// 检查 Pod 是否处于需要修复的状态
func (r *AutoHealPolicyReconciler) isPodFaulty(pod *corev1.Pod, conditions []aiopsv1alpha1.Condition) bool {
	// 简单示例：只检查 CrashLoopBackOff
	for _, cond := range conditions {
		if cond.Type == "CrashLoopBackOff" {
			for _, cs := range pod.Status.ContainerStatuses {
				if cs.State.Waiting != nil && cs.State.Waiting.Reason == "CrashLoopBackOff" {
					return true
				}
			}
		}
		// 可以扩展其他故障类型，如 ImagePullBackOff、OOMKilled 等
	}
	return false
}

// 对 action 进行规范化
func normalizeAction(action string) string {
	action = strings.ToLower(strings.TrimSpace(action))
	restartKeywords := []string{"restart", "重启", "启动", "重新启动", "reboot", "restart_pod"}
	for _, kw := range restartKeywords {
		if strings.Contains(action, kw) {
			return "restart"
		}
	}
	return action
}

// 调用 Ollama 分析并返回建议动作（可选）
func (r *AutoHealPolicyReconciler) callOllama(pod *corev1.Pod, events, logs string, model string) (string, error) {
	prompt := fmt.Sprintf(`You are a Kubernetes SRE expert. The following Pod is in CrashLoopBackOff state:
Namespace: %s
Pod Name: %s
Recent Events: %s
Last Logs: %s
This Pod is continuously crashing. The appropriate action is to restart the Pod. Return a JSON object with action: "restart" and a brief reason. Output format: {"action": "restart", "reason": "..."}`, pod.Namespace, pod.Name, events, logs)

	reqBody := map[string]interface{}{
		"model":  model,
		"prompt": prompt,
		"stream": false,
	}
	jsonData, _ := json.Marshal(reqBody)
	resp, err := http.Post(r.OllamaURL+"/api/generate", "application/json", strings.NewReader(string(jsonData)))
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	var ollamaResp struct {
		Response string `json:"response"`
	}
	if err := json.Unmarshal(body, &ollamaResp); err != nil {
		return "", err
	}

	// 尝试解析 JSON 响应
	start := strings.Index(ollamaResp.Response, "{")
	end := strings.LastIndex(ollamaResp.Response, "}")
	if start != -1 && end != -1 && end > start {
		jsonStr := ollamaResp.Response[start : end+1]
		var suggestion struct {
			Action string `json:"action"`
			Reason string `json:"reason"`
		}
		if err := json.Unmarshal([]byte(jsonStr), &suggestion); err == nil {
			return normalizeAction(suggestion.Action), nil
		}
	}
	return "", fmt.Errorf("无法解析 Ollama 响应")
}

// 获取 Pod 事件
func (r *AutoHealPolicyReconciler) getPodEvents(pod *corev1.Pod) string {
	events, err := r.K8sClient.CoreV1().Events(pod.Namespace).List(context.TODO(), metav1.ListOptions{
		FieldSelector: fmt.Sprintf("involvedObject.name=%s", pod.Name),
	})
	if err != nil {
		return fmt.Sprintf("获取事件失败: %v", err)
	}
	var lines []string
	for i, e := range events.Items {
		if i >= 5 {
			break
		}
		lines = append(lines, fmt.Sprintf("%s: %s", e.Reason, e.Message))
	}
	return strings.Join(lines, "\n")
}

// 获取 Pod 日志
func (r *AutoHealPolicyReconciler) getPodLogs(pod *corev1.Pod) string {
	tailLines := int64(20)
	req := r.K8sClient.CoreV1().Pods(pod.Namespace).GetLogs(pod.Name, &corev1.PodLogOptions{
		TailLines: &tailLines,
	})
	logs, err := req.Stream(context.TODO())
	if err != nil {
		return fmt.Sprintf("获取日志失败: %v", err)
	}
	defer logs.Close()

	buf := new(strings.Builder)
	_, err = io.Copy(buf, logs)
	if err != nil {
		return fmt.Sprintf("读取日志失败: %v", err)
	}
	return buf.String()
}

// 执行修复动作（目前只支持 restart）
func (r *AutoHealPolicyReconciler) executeAction(pod *corev1.Pod, action string) error {
    if action == "restart" {
        err := r.K8sClient.CoreV1().Pods(pod.Namespace).Delete(context.TODO(), pod.Name, metav1.DeleteOptions{})
        if err != nil && !apierrors.IsNotFound(err) {
            return fmt.Errorf("删除 Pod 失败: %v", err)
        }
        return nil
    }
    // 其他动作可以扩展
    return nil
}

// isInCooldown 检查 Pod 是否在冷却期内
func (r *AutoHealPolicyReconciler) isInCooldown(policy *aiopsv1alpha1.AutoHealPolicy, pod *corev1.Pod) bool {
    for _, record := range policy.Status.HealHistory {
        if record.PodName == pod.Name && record.Namespace == pod.Namespace {
            // 计算距离上次修复的时间
            if time.Since(record.LastHealTime.Time) < cooldownDuration {
                return true
            }
        }
    }
    return false
}

// updateHealHistory 更新或添加 Pod 的修复记录
func (r *AutoHealPolicyReconciler) updateHealHistory(ctx context.Context, policy *aiopsv1alpha1.AutoHealPolicy, pod *corev1.Pod) error {
    found := false
    for i, record := range policy.Status.HealHistory {
        if record.PodName == pod.Name && record.Namespace == pod.Namespace {
            // 更新已有记录
            policy.Status.HealHistory[i].LastHealTime = metav1.Now()
            policy.Status.HealHistory[i].HealCount++
            found = true
            break
        }
    }
    if !found {
        // 添加新记录
        policy.Status.HealHistory = append(policy.Status.HealHistory, aiopsv1alpha1.PodHealRecord{
            PodName:      pod.Name,
            Namespace:    pod.Namespace,
            LastHealTime: metav1.Now(),
            HealCount:    1,
        })
    }
    // 更新 status 子资源
    return r.Status().Update(ctx, policy)
}


// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
func (r *AutoHealPolicyReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := log.FromContext(ctx)

	// 1. 获取 AutoHealPolicy 对象
	var policy aiopsv1alpha1.AutoHealPolicy
	if err := r.Get(ctx, req.NamespacedName, &policy); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		log.Error(err, "无法获取 AutoHealPolicy")
		return ctrl.Result{}, err
	}

	// 2. 构建命名空间列表
	var namespaces []string
	if len(policy.Spec.NamespaceSelector.MatchNames) > 0 {
		namespaces = policy.Spec.NamespaceSelector.MatchNames
	} else if len(policy.Spec.NamespaceSelector.MatchLabels) > 0 {
		// 通过标签选择命名空间
		nsList := &corev1.NamespaceList{}
		sel := labels.SelectorFromSet(policy.Spec.NamespaceSelector.MatchLabels)
		if err := r.List(ctx, nsList, &client.ListOptions{LabelSelector: sel}); err != nil {
			log.Error(err, "无法列出命名空间")
			return ctrl.Result{}, err
		}
		for _, ns := range nsList.Items {
			namespaces = append(namespaces, ns.Name)
		}
	} else {
		log.Info("未指定命名空间选择器，跳过")
		return ctrl.Result{}, nil
	}

	// 3. 构建 Pod 选择器
	podSelector, err := metav1.LabelSelectorAsSelector(&policy.Spec.PodSelector)
	if err != nil {
		log.Error(err, "无效的 Pod 选择器")
		return ctrl.Result{}, err
	}

	// 4. 对每个命名空间列出匹配的 Pod
	var faultyPods []*corev1.Pod
	for _, ns := range namespaces {
		podList := &corev1.PodList{}
		if err := r.List(ctx, podList, &client.ListOptions{
			Namespace:     ns,
			LabelSelector: podSelector,
		}); err != nil {
			log.Error(err, "无法列出 Pod", "namespace", ns)
			continue
		}
		for i := range podList.Items {
			pod := &podList.Items[i]
			if r.isPodFaulty(pod, policy.Spec.Conditions) {
				faultyPods = append(faultyPods, pod)
			}
		}
	}

	if len(faultyPods) == 0 {
		// 没有故障 Pod，不需要修复
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	}

	// 5. 对每个故障 Pod 执行修复逻辑
	for _, pod := range faultyPods {
	    logger := log.WithValues("pod", pod.Name, "namespace", pod.Namespace)
    logger.Info("发现故障 Pod")

    // 检查冷却期
    if r.isInCooldown(&policy, pod) {
        logger.Info("Pod 在冷却期内，跳过修复")
        continue
    }

    // 可选：如果启用了 LLM 分析，则调用 Ollama（这里保留原有逻辑）
    if policy.Spec.EnableLLMAnalysis {
        events := r.getPodEvents(pod)
        logs := r.getPodLogs(pod)
        model := policy.Spec.Model
        if model == "" {
            model = "qwen:0.5b"
        }
        llmAction, err := r.callOllama(pod, events, logs, model)
        if err != nil {
            logger.Error(err, "调用 Ollama 失败")
        } else {
            logger.Info("Ollama 建议动作", "action", llmAction)
            // 如果希望用 LLM 的建议覆盖策略的 action，可以在这里修改
            // 这里我们仍然使用策略中定义的 action
        }
    }

    action := policy.Spec.Action
    if action == "restart" {
        // 先更新冷却记录（重要：在删除前记录）
        if err := r.updateHealHistory(ctx, &policy, pod); err != nil {
            logger.Error(err, "更新冷却记录失败，继续执行重启")
            // 即使更新失败，仍然尝试重启，但记录错误
        }

        logger.Info("执行重启动作")
        if err := r.executeAction(pod, "restart"); err != nil {
            // 如果 Pod 已经不存在（如已被其他控制器删除），忽略错误
            if !apierrors.IsNotFound(err) {
                logger.Error(err, "执行重启失败")
                continue
            }
            // Pod 不存在，视为已修复
        }

        // 更新 Policy 的整体状态（可选，保留原有统计）
        policy.Status.LastHealTime = &metav1.Time{Time: time.Now()}
        policy.Status.LastHealedPod = pod.Name
        policy.Status.Message = fmt.Sprintf("Restarted pod %s due to %s", pod.Name, "CrashLoopBackOff")
        if err := r.Status().Update(ctx, &policy); err != nil {
            logger.Error(err, "无法更新状态")
        }
    } else {
        logger.Info("忽略修复", "action", action)
    }
	}

	// 6. 返回并设置重新调谐时间（定期检查）
	return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *AutoHealPolicyReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&aiopsv1alpha1.AutoHealPolicy{}).
		Named("autohealpolicy").
		Complete(r)
}
