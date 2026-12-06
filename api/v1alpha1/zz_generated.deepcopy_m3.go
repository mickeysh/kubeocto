package v1alpha1

import (
	"k8s.io/apimachinery/pkg/runtime"
)

func (in *OptimizationConstraints) DeepCopyInto(out *OptimizationConstraints) {
	*out = *in
}

func (in *OptimizationConstraints) DeepCopy() *OptimizationConstraints {
	if in == nil {
		return nil
	}
	out := new(OptimizationConstraints)
	in.DeepCopyInto(out)
	return out
}

func (in *OptimizationSearchSpace) DeepCopyInto(out *OptimizationSearchSpace) {
	*out = *in
	if in.GPUMemoryUtilization != nil {
		out.GPUMemoryUtilization = make([]string, len(in.GPUMemoryUtilization))
		copy(out.GPUMemoryUtilization, in.GPUMemoryUtilization)
	}
	if in.MaxNumSeqs != nil {
		out.MaxNumSeqs = make([]int, len(in.MaxNumSeqs))
		copy(out.MaxNumSeqs, in.MaxNumSeqs)
	}
	if in.KVCacheDtype != nil {
		out.KVCacheDtype = make([]string, len(in.KVCacheDtype))
		copy(out.KVCacheDtype, in.KVCacheDtype)
	}
	if in.PrefixCaching != nil {
		out.PrefixCaching = make([]bool, len(in.PrefixCaching))
		copy(out.PrefixCaching, in.PrefixCaching)
	}
	if in.MaxContextWindow != nil {
		out.MaxContextWindow = make([]int, len(in.MaxContextWindow))
		copy(out.MaxContextWindow, in.MaxContextWindow)
	}
	if in.EnableThinking != nil {
		out.EnableThinking = make([]bool, len(in.EnableThinking))
		copy(out.EnableThinking, in.EnableThinking)
	}
	if in.Qwen4PleSSDOffload != nil {
		out.Qwen4PleSSDOffload = make([]bool, len(in.Qwen4PleSSDOffload))
		copy(out.Qwen4PleSSDOffload, in.Qwen4PleSSDOffload)
	}
	if in.Temperature != nil {
		out.Temperature = make([]string, len(in.Temperature))
		copy(out.Temperature, in.Temperature)
	}
}

func (in *ModelOptimizationSpec) DeepCopyInto(out *ModelOptimizationSpec) {
	*out = *in
	if in.Constraints != nil {
		out.Constraints = in.Constraints.DeepCopy()
	}
	in.SearchSpace.DeepCopyInto(&out.SearchSpace)
	if in.ApplyTrialIndex != nil {
		v := *in.ApplyTrialIndex
		out.ApplyTrialIndex = &v
	}
}

func (in *OptimizationTrialParams) DeepCopyInto(out *OptimizationTrialParams) {
	*out = *in
	if in.PrefixCaching != nil {
		v := *in.PrefixCaching
		out.PrefixCaching = &v
	}
	if in.EnableThinking != nil {
		v := *in.EnableThinking
		out.EnableThinking = &v
	}
	if in.Qwen4PleSSDOffload != nil {
		v := *in.Qwen4PleSSDOffload
		out.Qwen4PleSSDOffload = &v
	}
}

func (in *OptimizationTrialResult) DeepCopyInto(out *OptimizationTrialResult) {
	*out = *in
	in.Params.DeepCopyInto(&out.Params)
}

func (in *ModelOptimizationStatus) DeepCopyInto(out *ModelOptimizationStatus) {
	*out = *in
	if in.Trials != nil {
		out.Trials = make([]OptimizationTrialResult, len(in.Trials))
		for i := range in.Trials {
			in.Trials[i].DeepCopyInto(&out.Trials[i])
		}
	}
	if in.RecommendedTrial != nil {
		v := *in.RecommendedTrial
		out.RecommendedTrial = &v
	}
	if in.AppliedTrial != nil {
		v := *in.AppliedTrial
		out.AppliedTrial = &v
	}
	if in.StartedAt != nil {
		out.StartedAt = in.StartedAt.DeepCopy()
	}
	if in.CompletedAt != nil {
		out.CompletedAt = in.CompletedAt.DeepCopy()
	}
}

func (in *ModelOptimization) DeepCopyInto(out *ModelOptimization) {
	*out = *in
	out.TypeMeta = in.TypeMeta
	in.ObjectMeta.DeepCopyInto(&out.ObjectMeta)
	in.Spec.DeepCopyInto(&out.Spec)
	in.Status.DeepCopyInto(&out.Status)
}

func (in *ModelOptimization) DeepCopy() *ModelOptimization {
	if in == nil {
		return nil
	}
	out := new(ModelOptimization)
	in.DeepCopyInto(out)
	return out
}

func (in *ModelOptimization) DeepCopyObject() runtime.Object {
	if c := in.DeepCopy(); c != nil {
		return c
	}
	return nil
}

func (in *ModelOptimizationList) DeepCopyInto(out *ModelOptimizationList) {
	*out = *in
	out.TypeMeta = in.TypeMeta
	in.ListMeta.DeepCopyInto(&out.ListMeta)
	if in.Items != nil {
		out.Items = make([]ModelOptimization, len(in.Items))
		for i := range in.Items {
			in.Items[i].DeepCopyInto(&out.Items[i])
		}
	}
}

func (in *ModelOptimizationList) DeepCopy() *ModelOptimizationList {
	if in == nil {
		return nil
	}
	out := new(ModelOptimizationList)
	in.DeepCopyInto(out)
	return out
}

func (in *ModelOptimizationList) DeepCopyObject() runtime.Object {
	if c := in.DeepCopy(); c != nil {
		return c
	}
	return nil
}

// --- ModelEndpoint DeepCopy ---

func (in *ModelEndpointLiteLLMSpec) DeepCopyInto(out *ModelEndpointLiteLLMSpec) {
	*out = *in
}

func (in *ModelEndpointLiteLLMSpec) DeepCopy() *ModelEndpointLiteLLMSpec {
	if in == nil {
		return nil
	}
	out := new(ModelEndpointLiteLLMSpec)
	in.DeepCopyInto(out)
	return out
}

func (in *ModelEndpointGatewaySpec) DeepCopyInto(out *ModelEndpointGatewaySpec) {
	*out = *in
	if in.Hostnames != nil {
		out.Hostnames = make([]string, len(in.Hostnames))
		copy(out.Hostnames, in.Hostnames)
	}
}

func (in *ModelEndpointGatewaySpec) DeepCopy() *ModelEndpointGatewaySpec {
	if in == nil {
		return nil
	}
	out := new(ModelEndpointGatewaySpec)
	in.DeepCopyInto(out)
	return out
}

func (in *ModelEndpointSpec) DeepCopyInto(out *ModelEndpointSpec) {
	*out = *in
	if in.Backends != nil {
		out.Backends = make([]ModelEndpointBackend, len(in.Backends))
		copy(out.Backends, in.Backends)
	}
	if in.LiteLLM != nil {
		out.LiteLLM = in.LiteLLM.DeepCopy()
	}
	if in.Gateway != nil {
		out.Gateway = in.Gateway.DeepCopy()
	}
}

func (in *ModelEndpointStatus) DeepCopyInto(out *ModelEndpointStatus) {
	*out = *in
	if in.ResolvedBackends != nil {
		out.ResolvedBackends = make([]ModelEndpointBackendStatus, len(in.ResolvedBackends))
		copy(out.ResolvedBackends, in.ResolvedBackends)
	}
	if in.LastSyncedAt != nil {
		out.LastSyncedAt = in.LastSyncedAt.DeepCopy()
	}
}

func (in *ModelEndpoint) DeepCopyInto(out *ModelEndpoint) {
	*out = *in
	out.TypeMeta = in.TypeMeta
	in.ObjectMeta.DeepCopyInto(&out.ObjectMeta)
	in.Spec.DeepCopyInto(&out.Spec)
	in.Status.DeepCopyInto(&out.Status)
}

func (in *ModelEndpoint) DeepCopy() *ModelEndpoint {
	if in == nil {
		return nil
	}
	out := new(ModelEndpoint)
	in.DeepCopyInto(out)
	return out
}

func (in *ModelEndpoint) DeepCopyObject() runtime.Object {
	if c := in.DeepCopy(); c != nil {
		return c
	}
	return nil
}

func (in *ModelEndpointList) DeepCopyInto(out *ModelEndpointList) {
	*out = *in
	out.TypeMeta = in.TypeMeta
	in.ListMeta.DeepCopyInto(&out.ListMeta)
	if in.Items != nil {
		out.Items = make([]ModelEndpoint, len(in.Items))
		for i := range in.Items {
			in.Items[i].DeepCopyInto(&out.Items[i])
		}
	}
}

func (in *ModelEndpointList) DeepCopy() *ModelEndpointList {
	if in == nil {
		return nil
	}
	out := new(ModelEndpointList)
	in.DeepCopyInto(out)
	return out
}

func (in *ModelEndpointList) DeepCopyObject() runtime.Object {
	if c := in.DeepCopy(); c != nil {
		return c
	}
	return nil
}

