package v1alpha1

import (
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	runtime "k8s.io/apimachinery/pkg/runtime"
)

func (in *SecretKeyRef) DeepCopyInto(out *SecretKeyRef) {
	*out = *in
}

func (in *SecretKeyRef) DeepCopy() *SecretKeyRef {
	if in == nil {
		return nil
	}
	out := new(SecretKeyRef)
	in.DeepCopyInto(out)
	return out
}

func (in *OmlxServerConfig) DeepCopyInto(out *OmlxServerConfig) {
	*out = *in
	if in.AuthSecretRef != nil {
		in, out := &in.AuthSecretRef, &out.AuthSecretRef
		*out = new(SecretKeyRef)
		**out = **in
	}
	if in.HFTokenSecretRef != nil {
		in, out := &in.HFTokenSecretRef, &out.HFTokenSecretRef
		*out = new(SecretKeyRef)
		**out = **in
	}
	if in.GlobalSettings != nil {
		in, out := &in.GlobalSettings, &out.GlobalSettings
		*out = new(apiextensionsv1.JSON)
		(*in).DeepCopyInto(*out)
	}
}

func (in *OmlxServerConfig) DeepCopy() *OmlxServerConfig {
	if in == nil {
		return nil
	}
	out := new(OmlxServerConfig)
	in.DeepCopyInto(out)
	return out
}

func (in *KubernetesServerConfig) DeepCopyInto(out *KubernetesServerConfig) {
	*out = *in
}

func (in *KubernetesServerConfig) DeepCopy() *KubernetesServerConfig {
	if in == nil {
		return nil
	}
	out := new(KubernetesServerConfig)
	in.DeepCopyInto(out)
	return out
}

func (in *TensorFoldServerConfig) DeepCopyInto(out *TensorFoldServerConfig) {
	*out = *in
	if in.AuthSecretRef != nil {
		in, out := &in.AuthSecretRef, &out.AuthSecretRef
		*out = new(SecretKeyRef)
		**out = **in
	}
}

func (in *TensorFoldServerConfig) DeepCopy() *TensorFoldServerConfig {
	if in == nil {
		return nil
	}
	out := new(TensorFoldServerConfig)
	in.DeepCopyInto(out)
	return out
}

func (in *TensorFoldModelConfig) DeepCopyInto(out *TensorFoldModelConfig) {
	*out = *in
	if in.ExtraArgs != nil {
		in, out := &in.ExtraArgs, &out.ExtraArgs
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
}

func (in *TensorFoldModelConfig) DeepCopy() *TensorFoldModelConfig {
	if in == nil {
		return nil
	}
	out := new(TensorFoldModelConfig)
	in.DeepCopyInto(out)
	return out
}

func (in *ModelServerSpec) DeepCopyInto(out *ModelServerSpec) {
	*out = *in
	if in.Omlx != nil {
		in, out := &in.Omlx, &out.Omlx
		*out = new(OmlxServerConfig)
		(*in).DeepCopyInto(*out)
	}
	if in.Kubernetes != nil {
		in, out := &in.Kubernetes, &out.Kubernetes
		*out = new(KubernetesServerConfig)
		**out = **in
	}
	if in.TensorFold != nil {
		in, out := &in.TensorFold, &out.TensorFold
		*out = new(TensorFoldServerConfig)
		(*in).DeepCopyInto(*out)
	}
}

func (in *ModelServerSpec) DeepCopy() *ModelServerSpec {
	if in == nil {
		return nil
	}
	out := new(ModelServerSpec)
	in.DeepCopyInto(out)
	return out
}

func (in *ModelServerStatus) DeepCopyInto(out *ModelServerStatus) {
	*out = *in
	if in.Models != nil {
		in, out := &in.Models, &out.Models
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.UnmanagedModels != nil {
		in, out := &in.UnmanagedModels, &out.UnmanagedModels
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.LastSyncTime != nil {
		in, out := &in.LastSyncTime, &out.LastSyncTime
		*out = (*in).DeepCopy()
	}
	if in.Conditions != nil {
		in, out := &in.Conditions, &out.Conditions
		*out = make([]metav1.Condition, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
}

func (in *ModelServerStatus) DeepCopy() *ModelServerStatus {
	if in == nil {
		return nil
	}
	out := new(ModelServerStatus)
	in.DeepCopyInto(out)
	return out
}

func (in *ModelServer) DeepCopyInto(out *ModelServer) {
	*out = *in
	out.TypeMeta = in.TypeMeta
	in.ObjectMeta.DeepCopyInto(&out.ObjectMeta)
	in.Spec.DeepCopyInto(&out.Spec)
	in.Status.DeepCopyInto(&out.Status)
}

func (in *ModelServer) DeepCopy() *ModelServer {
	if in == nil {
		return nil
	}
	out := new(ModelServer)
	in.DeepCopyInto(out)
	return out
}

func (in *ModelServer) DeepCopyObject() runtime.Object {
	if c := in.DeepCopy(); c != nil {
		return c
	}
	return nil
}

func (in *ModelServerList) DeepCopyInto(out *ModelServerList) {
	*out = *in
	out.TypeMeta = in.TypeMeta
	in.ListMeta.DeepCopyInto(&out.ListMeta)
	if in.Items != nil {
		in, out := &in.Items, &out.Items
		*out = make([]ModelServer, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
}

func (in *ModelServerList) DeepCopy() *ModelServerList {
	if in == nil {
		return nil
	}
	out := new(ModelServerList)
	in.DeepCopyInto(out)
	return out
}

func (in *ModelServerList) DeepCopyObject() runtime.Object {
	if c := in.DeepCopy(); c != nil {
		return c
	}
	return nil
}

func (in *SmokeTestSpec) DeepCopyInto(out *SmokeTestSpec) {
	*out = *in
	if in.Documents != nil {
		in, out := &in.Documents, &out.Documents
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.AuthSecretRef != nil {
		in, out := &in.AuthSecretRef, &out.AuthSecretRef
		*out = new(SecretKeyRef)
		**out = **in
	}
	if in.RollbackOnFailure != nil {
		in, out := &in.RollbackOnFailure, &out.RollbackOnFailure
		*out = new(bool)
		**out = **in
	}
}

func (in *SmokeTestSpec) DeepCopy() *SmokeTestSpec {
	if in == nil {
		return nil
	}
	out := new(SmokeTestSpec)
	in.DeepCopyInto(out)
	return out
}

func (in *OmlxModelConfig) DeepCopyInto(out *OmlxModelConfig) {
	*out = *in
	if in.Pinned != nil {
		in, out := &in.Pinned, &out.Pinned
		*out = new(bool)
		**out = **in
	}
	if in.Settings != nil {
		in, out := &in.Settings, &out.Settings
		*out = new(apiextensionsv1.JSON)
		(*in).DeepCopyInto(*out)
	}
}

func (in *OmlxModelConfig) DeepCopy() *OmlxModelConfig {
	if in == nil {
		return nil
	}
	out := new(OmlxModelConfig)
	in.DeepCopyInto(out)
	return out
}

func (in *ObjectMetaTemplate) DeepCopyInto(out *ObjectMetaTemplate) {
	*out = *in
	if in.Labels != nil {
		in, out := &in.Labels, &out.Labels
		*out = make(map[string]string, len(*in))
		for k, v := range *in {
			(*out)[k] = v
		}
	}
	if in.Annotations != nil {
		in, out := &in.Annotations, &out.Annotations
		*out = make(map[string]string, len(*in))
		for k, v := range *in {
			(*out)[k] = v
		}
	}
}

func (in *ObjectMetaTemplate) DeepCopy() *ObjectMetaTemplate {
	if in == nil {
		return nil
	}
	out := new(ObjectMetaTemplate)
	in.DeepCopyInto(out)
	return out
}

func (in *KubernetesModelConfig) DeepCopyInto(out *KubernetesModelConfig) {
	*out = *in
	if in.DeploymentNames != nil {
		in, out := &in.DeploymentNames, &out.DeploymentNames
		*out = make(map[string]string, len(*in))
		for k, v := range *in {
			(*out)[k] = v
		}
	}
	if in.DeploymentMetadata != nil {
		in, out := &in.DeploymentMetadata, &out.DeploymentMetadata
		*out = new(ObjectMetaTemplate)
		(*in).DeepCopyInto(*out)
	}
	if in.Strategy != nil {
		in, out := &in.Strategy, &out.Strategy
		*out = new(appsv1.DeploymentStrategy)
		(*in).DeepCopyInto(*out)
	}
	in.Template.DeepCopyInto(&out.Template)
	if in.FailFastOnMountError != nil {
		in, out := &in.FailFastOnMountError, &out.FailFastOnMountError
		*out = new(bool)
		**out = **in
	}
}

func (in *KubernetesModelConfig) DeepCopy() *KubernetesModelConfig {
	if in == nil {
		return nil
	}
	out := new(KubernetesModelConfig)
	in.DeepCopyInto(out)
	return out
}

func (in *ModelServiceSpec) DeepCopyInto(out *ModelServiceSpec) {
	*out = *in
	if in.Annotations != nil {
		in, out := &in.Annotations, &out.Annotations
		*out = make(map[string]string, len(*in))
		for key, val := range *in {
			(*out)[key] = val
		}
	}
}

func (in *ModelServiceSpec) DeepCopy() *ModelServiceSpec {
	if in == nil {
		return nil
	}
	out := new(ModelServiceSpec)
	in.DeepCopyInto(out)
	return out
}

func (in *KVOffloadSpec) DeepCopyInto(out *KVOffloadSpec) {
	*out = *in
	if in.CPUBufferGB != nil {
		in, out := &in.CPUBufferGB, &out.CPUBufferGB
		*out = new(int32)
		**out = **in
	}
}

func (in *KVOffloadSpec) DeepCopy() *KVOffloadSpec {
	if in == nil {
		return nil
	}
	out := new(KVOffloadSpec)
	in.DeepCopyInto(out)
	return out
}

func (in *QualificationThresholds) DeepCopyInto(out *QualificationThresholds) {
	*out = *in
	if in.MaxTTFTRegressionPercent != nil {
		in, out := &in.MaxTTFTRegressionPercent, &out.MaxTTFTRegressionPercent
		*out = new(float64)
		**out = **in
	}
	if in.MaxThroughputRegressionPercent != nil {
		in, out := &in.MaxThroughputRegressionPercent, &out.MaxThroughputRegressionPercent
		*out = new(float64)
		**out = **in
	}
	if in.MaxQualityRegressionPercent != nil {
		in, out := &in.MaxQualityRegressionPercent, &out.MaxQualityRegressionPercent
		*out = new(float64)
		**out = **in
	}
}

func (in *QualificationThresholds) DeepCopy() *QualificationThresholds {
	if in == nil {
		return nil
	}
	out := new(QualificationThresholds)
	in.DeepCopyInto(out)
	return out
}

func (in *QualificationSpec) DeepCopyInto(out *QualificationSpec) {
	*out = *in
	if in.Thresholds != nil {
		in, out := &in.Thresholds, &out.Thresholds
		*out = new(QualificationThresholds)
		(*in).DeepCopyInto(*out)
	}
	if in.RollbackOnFailure != nil {
		in, out := &in.RollbackOnFailure, &out.RollbackOnFailure
		*out = new(bool)
		**out = **in
	}
}

func (in *QualificationSpec) DeepCopy() *QualificationSpec {
	if in == nil {
		return nil
	}
	out := new(QualificationSpec)
	in.DeepCopyInto(out)
	return out
}

func (in *QualificationStatus) DeepCopyInto(out *QualificationStatus) {
	*out = *in
	if in.EvaluatedAt != nil {
		in, out := &in.EvaluatedAt, &out.EvaluatedAt
		*out = (*in).DeepCopy()
	}
}

func (in *QualificationStatus) DeepCopy() *QualificationStatus {
	if in == nil {
		return nil
	}
	out := new(QualificationStatus)
	in.DeepCopyInto(out)
	return out
}

func (in *ModelSpec) DeepCopyInto(out *ModelSpec) {
	*out = *in
	if in.Provenance != nil {
		in, out := &in.Provenance, &out.Provenance
		*out = new(ModelProvenance)
		**out = **in
	}
	if in.ServerRefs != nil {
		in, out := &in.ServerRefs, &out.ServerRefs
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.SmokeTest != nil {
		in, out := &in.SmokeTest, &out.SmokeTest
		*out = new(SmokeTestSpec)
		(*in).DeepCopyInto(*out)
	}
	if in.Qualification != nil {
		in, out := &in.Qualification, &out.Qualification
		*out = new(QualificationSpec)
		(*in).DeepCopyInto(*out)
	}
	if in.Service != nil {
		in, out := &in.Service, &out.Service
		*out = new(ModelServiceSpec)
		(*in).DeepCopyInto(*out)
	}
	if in.Omlx != nil {
		in, out := &in.Omlx, &out.Omlx
		*out = new(OmlxModelConfig)
		(*in).DeepCopyInto(*out)
	}
	if in.TensorFold != nil {
		in, out := &in.TensorFold, &out.TensorFold
		*out = new(TensorFoldModelConfig)
		(*in).DeepCopyInto(*out)
	}
	if in.Kubernetes != nil {
		in, out := &in.Kubernetes, &out.Kubernetes
		*out = new(KubernetesModelConfig)
		(*in).DeepCopyInto(*out)
	}
	if in.KServe != nil {
		in, out := &in.KServe, &out.KServe
		*out = new(KServeModelConfig)
		(*in).DeepCopyInto(*out)
	}
	if in.CacheRef != nil {
		in, out := &in.CacheRef, &out.CacheRef
		*out = new(CacheRefSpec)
		(*in).DeepCopyInto(*out)
	}
	if in.KVOffload != nil {
		in, out := &in.KVOffload, &out.KVOffload
		*out = new(KVOffloadSpec)
		(*in).DeepCopyInto(*out)
	}
	if in.RevisionHistoryLimit != nil {
		in, out := &in.RevisionHistoryLimit, &out.RevisionHistoryLimit
		*out = new(int32)
		**out = **in
	}
	if in.Replicas != nil {
		in, out := &in.Replicas, &out.Replicas
		*out = new(int32)
		**out = **in
	}
}

func (in *KServeAdoptRef) DeepCopyInto(out *KServeAdoptRef) {
	*out = *in
	if in.ObserveOnly != nil {
		in, out := &in.ObserveOnly, &out.ObserveOnly
		*out = new(bool)
		**out = **in
	}
}

func (in *KServeAdoptRef) DeepCopy() *KServeAdoptRef {
	if in == nil {
		return nil
	}
	out := new(KServeAdoptRef)
	in.DeepCopyInto(out)
	return out
}

func (in *KServeLLMConfig) DeepCopyInto(out *KServeLLMConfig) {
	*out = *in
	if in.EnableRouter != nil {
		in, out := &in.EnableRouter, &out.EnableRouter
		*out = new(bool)
		**out = **in
	}
}

func (in *KServeLLMConfig) DeepCopy() *KServeLLMConfig {
	if in == nil {
		return nil
	}
	out := new(KServeLLMConfig)
	in.DeepCopyInto(out)
	return out
}

func (in *KServeModelConfig) DeepCopyInto(out *KServeModelConfig) {
	*out = *in
	if in.MinReplicas != nil {
		in, out := &in.MinReplicas, &out.MinReplicas
		*out = new(int32)
		**out = **in
	}
	if in.MaxReplicas != nil {
		in, out := &in.MaxReplicas, &out.MaxReplicas
		*out = new(int32)
		**out = **in
	}
	if in.ScaleTarget != nil {
		in, out := &in.ScaleTarget, &out.ScaleTarget
		*out = new(int32)
		**out = **in
	}
	if in.LLM != nil {
		in, out := &in.LLM, &out.LLM
		*out = new(KServeLLMConfig)
		(*in).DeepCopyInto(*out)
	}
	if in.AdoptExisting != nil {
		in, out := &in.AdoptExisting, &out.AdoptExisting
		*out = new(KServeAdoptRef)
		(*in).DeepCopyInto(*out)
	}
	if in.PredictorTemplate != nil {
		in, out := &in.PredictorTemplate, &out.PredictorTemplate
		*out = new(corev1.PodTemplateSpec)
		(*in).DeepCopyInto(*out)
	}
}

func (in *KServeModelConfig) DeepCopy() *KServeModelConfig {
	if in == nil {
		return nil
	}
	out := new(KServeModelConfig)
	in.DeepCopyInto(out)
	return out
}

func (in *ModelSpec) DeepCopy() *ModelSpec {
	if in == nil {
		return nil
	}
	out := new(ModelSpec)
	in.DeepCopyInto(out)
	return out
}

func (in *ServerModelStatus) DeepCopyInto(out *ServerModelStatus) {
	*out = *in
}

func (in *ServerModelStatus) DeepCopy() *ServerModelStatus {
	if in == nil {
		return nil
	}
	out := new(ServerModelStatus)
	in.DeepCopyInto(out)
	return out
}

func (in *ModelStatus) DeepCopyInto(out *ModelStatus) {
	*out = *in
	if in.Servers != nil {
		in, out := &in.Servers, &out.Servers
		*out = make([]ServerModelStatus, len(*in))
		copy(*out, *in)
	}
	if in.LastSyncTime != nil {
		in, out := &in.LastSyncTime, &out.LastSyncTime
		*out = (*in).DeepCopy()
	}
	if in.Conditions != nil {
		in, out := &in.Conditions, &out.Conditions
		*out = make([]metav1.Condition, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
	if in.Revisions != nil {
		in, out := &in.Revisions, &out.Revisions
		*out = make([]ModelRevision, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
	if in.Qualification != nil {
		in, out := &in.Qualification, &out.Qualification
		*out = new(QualificationStatus)
		(*in).DeepCopyInto(*out)
	}
}

func (in *ModelRevision) DeepCopyInto(out *ModelRevision) {
	*out = *in
	in.Timestamp.DeepCopyInto(&out.Timestamp)
}

func (in *ModelRevision) DeepCopy() *ModelRevision {
	if in == nil {
		return nil
	}
	out := new(ModelRevision)
	in.DeepCopyInto(out)
	return out
}

func (in *ModelStatus) DeepCopy() *ModelStatus {
	if in == nil {
		return nil
	}
	out := new(ModelStatus)
	in.DeepCopyInto(out)
	return out
}

func (in *Model) DeepCopyInto(out *Model) {
	*out = *in
	out.TypeMeta = in.TypeMeta
	in.ObjectMeta.DeepCopyInto(&out.ObjectMeta)
	in.Spec.DeepCopyInto(&out.Spec)
	in.Status.DeepCopyInto(&out.Status)
}

func (in *Model) DeepCopy() *Model {
	if in == nil {
		return nil
	}
	out := new(Model)
	in.DeepCopyInto(out)
	return out
}

func (in *Model) DeepCopyObject() runtime.Object {
	if c := in.DeepCopy(); c != nil {
		return c
	}
	return nil
}

func (in *ModelList) DeepCopyInto(out *ModelList) {
	*out = *in
	out.TypeMeta = in.TypeMeta
	in.ListMeta.DeepCopyInto(&out.ListMeta)
	if in.Items != nil {
		in, out := &in.Items, &out.Items
		*out = make([]Model, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
}

func (in *ModelList) DeepCopy() *ModelList {
	if in == nil {
		return nil
	}
	out := new(ModelList)
	in.DeepCopyInto(out)
	return out
}

func (in *ModelList) DeepCopyObject() runtime.Object {
	if c := in.DeepCopy(); c != nil {
		return c
	}
	return nil
}
