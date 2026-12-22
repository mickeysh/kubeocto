package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

func (in *CacheRefSpec) DeepCopyInto(out *CacheRefSpec) {
	*out = *in
	if in.MountKernels != nil {
		in, out := &in.MountKernels, &out.MountKernels
		*out = new(bool)
		**out = **in
	}
	if in.InjectHFToken != nil {
		in, out := &in.InjectHFToken, &out.InjectHFToken
		*out = new(bool)
		**out = **in
	}
}

func (in *CacheRefSpec) DeepCopy() *CacheRefSpec {
	if in == nil {
		return nil
	}
	out := new(CacheRefSpec)
	in.DeepCopyInto(out)
	return out
}

func (in *ModelCacheStorageSpec) DeepCopyInto(out *ModelCacheStorageSpec) {
	*out = *in
	if in.AccessModes != nil {
		in, out := &in.AccessModes, &out.AccessModes
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
}

func (in *ModelCacheStorageSpec) DeepCopy() *ModelCacheStorageSpec {
	if in == nil {
		return nil
	}
	out := new(ModelCacheStorageSpec)
	in.DeepCopyInto(out)
	return out
}

func (in *ModelCacheContentsSpec) DeepCopyInto(out *ModelCacheContentsSpec) {
	*out = *in
	if in.Models != nil {
		in, out := &in.Models, &out.Models
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.Datasets != nil {
		in, out := &in.Datasets, &out.Datasets
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.IncludeKernels != nil {
		in, out := &in.IncludeKernels, &out.IncludeKernels
		*out = new(bool)
		**out = **in
	}
}

func (in *ModelCacheContentsSpec) DeepCopy() *ModelCacheContentsSpec {
	if in == nil {
		return nil
	}
	out := new(ModelCacheContentsSpec)
	in.DeepCopyInto(out)
	return out
}

func (in *ModelCachePrewarmSpec) DeepCopyInto(out *ModelCachePrewarmSpec) {
	*out = *in
}

func (in *ModelCachePrewarmSpec) DeepCopy() *ModelCachePrewarmSpec {
	if in == nil {
		return nil
	}
	out := new(ModelCachePrewarmSpec)
	in.DeepCopyInto(out)
	return out
}

func (in *KServeLocalModelConfig) DeepCopyInto(out *KServeLocalModelConfig) {
	*out = *in
	if in.NodeGroups != nil {
		in, out := &in.NodeGroups, &out.NodeGroups
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
}

func (in *KServeLocalModelConfig) DeepCopy() *KServeLocalModelConfig {
	if in == nil {
		return nil
	}
	out := new(KServeLocalModelConfig)
	in.DeepCopyInto(out)
	return out
}

func (in *ModelCacheSpec) DeepCopyInto(out *ModelCacheSpec) {
	*out = *in
	in.Storage.DeepCopyInto(&out.Storage)
	if in.KServeLocalModel != nil {
		in, out := &in.KServeLocalModel, &out.KServeLocalModel
		*out = new(KServeLocalModelConfig)
		(*in).DeepCopyInto(*out)
	}
	if in.HFTokenSecretRef != nil {
		in, out := &in.HFTokenSecretRef, &out.HFTokenSecretRef
		*out = new(SecretKeyRef)
		**out = **in
	}
	if in.Contents != nil {
		in, out := &in.Contents, &out.Contents
		*out = new(ModelCacheContentsSpec)
		(*in).DeepCopyInto(*out)
	}
	if in.Prewarm != nil {
		in, out := &in.Prewarm, &out.Prewarm
		*out = new(ModelCachePrewarmSpec)
		(*in).DeepCopyInto(*out)
	}
}

func (in *ModelCacheSpec) DeepCopy() *ModelCacheSpec {
	if in == nil {
		return nil
	}
	out := new(ModelCacheSpec)
	in.DeepCopyInto(out)
	return out
}

func (in *CachedArtifact) DeepCopyInto(out *CachedArtifact) {
	*out = *in
}

func (in *CachedArtifact) DeepCopy() *CachedArtifact {
	if in == nil {
		return nil
	}
	out := new(CachedArtifact)
	in.DeepCopyInto(out)
	return out
}

func (in *ModelCacheStatus) DeepCopyInto(out *ModelCacheStatus) {
	*out = *in
	if in.AccessModes != nil {
		in, out := &in.AccessModes, &out.AccessModes
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.CachedItems != nil {
		in, out := &in.CachedItems, &out.CachedItems
		*out = make([]CachedArtifact, len(*in))
		copy(*out, *in)
	}
	if in.AttachedModels != nil {
		in, out := &in.AttachedModels, &out.AttachedModels
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.AttachedBenchmarks != nil {
		in, out := &in.AttachedBenchmarks, &out.AttachedBenchmarks
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.LastWarmTime != nil {
		in, out := &in.LastWarmTime, &out.LastWarmTime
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

func (in *ModelCacheStatus) DeepCopy() *ModelCacheStatus {
	if in == nil {
		return nil
	}
	out := new(ModelCacheStatus)
	in.DeepCopyInto(out)
	return out
}

func (in *ModelCache) DeepCopyInto(out *ModelCache) {
	*out = *in
	out.TypeMeta = in.TypeMeta
	in.ObjectMeta.DeepCopyInto(&out.ObjectMeta)
	in.Spec.DeepCopyInto(&out.Spec)
	in.Status.DeepCopyInto(&out.Status)
}

func (in *ModelCache) DeepCopy() *ModelCache {
	if in == nil {
		return nil
	}
	out := new(ModelCache)
	in.DeepCopyInto(out)
	return out
}

func (in *ModelCache) DeepCopyObject() runtime.Object {
	if c := in.DeepCopy(); c != nil {
		return c
	}
	return nil
}

func (in *ModelCacheList) DeepCopyInto(out *ModelCacheList) {
	*out = *in
	out.TypeMeta = in.TypeMeta
	in.ListMeta.DeepCopyInto(&out.ListMeta)
	if in.Items != nil {
		in, out := &in.Items, &out.Items
		*out = make([]ModelCache, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
}

func (in *ModelCacheList) DeepCopy() *ModelCacheList {
	if in == nil {
		return nil
	}
	out := new(ModelCacheList)
	in.DeepCopyInto(out)
	return out
}

func (in *ModelCacheList) DeepCopyObject() runtime.Object {
	if c := in.DeepCopy(); c != nil {
		return c
	}
	return nil
}
