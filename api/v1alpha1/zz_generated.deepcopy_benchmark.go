package v1alpha1

import (
	runtime "k8s.io/apimachinery/pkg/runtime"
)

func (in *BenchmarkPerfSpec) DeepCopyInto(out *BenchmarkPerfSpec) {
	*out = *in
	if in.Concurrency != nil {
		in, out := &in.Concurrency, &out.Concurrency
		*out = make([]int, len(*in))
		copy(*out, *in)
	}
	if in.ScrapeMTPMetrics != nil {
		in, out := &in.ScrapeMTPMetrics, &out.ScrapeMTPMetrics
		*out = new(bool)
		**out = **in
	}
}

func (in *BenchmarkPerfSpec) DeepCopy() *BenchmarkPerfSpec {
	if in == nil {
		return nil
	}
	out := new(BenchmarkPerfSpec)
	in.DeepCopyInto(out)
	return out
}

func (in *BenchmarkQualitySpec) DeepCopyInto(out *BenchmarkQualitySpec) {
	*out = *in
	if in.Categories != nil {
		in, out := &in.Categories, &out.Categories
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.ContextLengths != nil {
		in, out := &in.ContextLengths, &out.ContextLengths
		*out = make([]int, len(*in))
		copy(*out, *in)
	}
}

func (in *BenchmarkQualitySpec) DeepCopy() *BenchmarkQualitySpec {
	if in == nil {
		return nil
	}
	out := new(BenchmarkQualitySpec)
	in.DeepCopyInto(out)
	return out
}

func (in *BenchmarkLMEvalSpec) DeepCopyInto(out *BenchmarkLMEvalSpec) {
	*out = *in
	if in.Tasks != nil {
		in, out := &in.Tasks, &out.Tasks
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.NumFewshot != nil {
		in, out := &in.NumFewshot, &out.NumFewshot
		*out = new(int)
		**out = **in
	}
	if in.HFTokenSecretRef != nil {
		in, out := &in.HFTokenSecretRef, &out.HFTokenSecretRef
		*out = new(SecretKeyRef)
		**out = **in
	}
	if in.IncludePerf != nil {
		in, out := &in.IncludePerf, &out.IncludePerf
		*out = new(bool)
		**out = **in
	}
}

func (in *BenchmarkLMEvalSpec) DeepCopy() *BenchmarkLMEvalSpec {
	if in == nil {
		return nil
	}
	out := new(BenchmarkLMEvalSpec)
	in.DeepCopyInto(out)
	return out
}

func (in *ModelBenchmarkSpec) DeepCopyInto(out *ModelBenchmarkSpec) {
	*out = *in
	if in.Performance != nil {
		in, out := &in.Performance, &out.Performance
		*out = new(BenchmarkPerfSpec)
		(*in).DeepCopyInto(*out)
	}
	if in.LongContext != nil {
		in, out := &in.LongContext, &out.LongContext
		*out = new(BenchmarkLongContextSpec)
		**out = **in
	}
	if in.Quality != nil {
		in, out := &in.Quality, &out.Quality
		*out = new(BenchmarkQualitySpec)
		(*in).DeepCopyInto(*out)
	}
	if in.LMEval != nil {
		in, out := &in.LMEval, &out.LMEval
		*out = new(BenchmarkLMEvalSpec)
		(*in).DeepCopyInto(*out)
	}
	if in.AuthSecretRef != nil {
		in, out := &in.AuthSecretRef, &out.AuthSecretRef
		*out = new(SecretKeyRef)
		**out = **in
	}
	if in.CacheRef != nil {
		in, out := &in.CacheRef, &out.CacheRef
		*out = new(CacheRefSpec)
		(*in).DeepCopyInto(*out)
	}
	if in.HistoryLimit != nil {
		in, out := &in.HistoryLimit, &out.HistoryLimit
		*out = new(int32)
		**out = **in
	}
	if in.KVCache != nil {
		in, out := &in.KVCache, &out.KVCache
		*out = new(BenchmarkKVCacheSpec)
		(*in).DeepCopyInto(*out)
	}
	if in.Workload != nil {
		in, out := &in.Workload, &out.Workload
		*out = new(BenchmarkWorkloadSpec)
		**out = **in
	}
	if in.Runner != nil {
		in, out := &in.Runner, &out.Runner
		*out = new(BenchmarkRunnerSpec)
		(*in).DeepCopyInto(*out)
	}
}

func (in *BenchmarkKVCacheSpec) DeepCopyInto(out *BenchmarkKVCacheSpec) {
	*out = *in
	if in.ContextLengths != nil {
		in, out := &in.ContextLengths, &out.ContextLengths
		*out = make([]int, len(*in))
		copy(*out, *in)
	}
}

func (in *BenchmarkKVCacheResult) DeepCopyInto(out *BenchmarkKVCacheResult) {
	*out = *in
	if in.Points != nil {
		in, out := &in.Points, &out.Points
		*out = make([]BenchmarkKVCachePoint, len(*in))
		copy(*out, *in)
	}
}

func (in *S3ArtifactConfig) DeepCopyInto(out *S3ArtifactConfig) {
	*out = *in
	if in.CredentialsSecretRef != nil {
		in, out := &in.CredentialsSecretRef, &out.CredentialsSecretRef
		*out = new(SecretKeyRef)
		**out = **in
	}
	if in.SaveTelemetry != nil {
		in, out := &in.SaveTelemetry, &out.SaveTelemetry
		*out = new(bool)
		**out = **in
	}
}

func (in *BenchmarkRunnerSpec) DeepCopyInto(out *BenchmarkRunnerSpec) {
	*out = *in
	if in.Command != nil {
		in, out := &in.Command, &out.Command
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.Args != nil {
		in, out := &in.Args, &out.Args
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.ArtifactUpload != nil {
		in, out := &in.ArtifactUpload, &out.ArtifactUpload
		*out = new(S3ArtifactConfig)
		(*in).DeepCopyInto(*out)
	}
}

func (in *ModelBenchmarkSpec) DeepCopy() *ModelBenchmarkSpec {
	if in == nil {
		return nil
	}
	out := new(ModelBenchmarkSpec)
	in.DeepCopyInto(out)
	return out
}

func (in *BenchmarkHardwareSnapshot) DeepCopyInto(out *BenchmarkHardwareSnapshot) {
	*out = *in
}

func (in *BenchmarkHardwareSnapshot) DeepCopy() *BenchmarkHardwareSnapshot {
	if in == nil {
		return nil
	}
	out := new(BenchmarkHardwareSnapshot)
	in.DeepCopyInto(out)
	return out
}

func (in *BenchmarkPerfResult) DeepCopyInto(out *BenchmarkPerfResult) {
	*out = *in
	if in.Levels != nil {
		in, out := &in.Levels, &out.Levels
		*out = make([]BenchmarkConcurrencyLevel, len(*in))
		copy(*out, *in)
	}
	if in.DomainC1 != nil {
		in, out := &in.DomainC1, &out.DomainC1
		*out = new(BenchmarkDomainC1Result)
		**out = **in
	}
	if in.MTP != nil {
		in, out := &in.MTP, &out.MTP
		*out = new(BenchmarkMTPMetrics)
		**out = **in
	}
}

func (in *BenchmarkLongContextResult) DeepCopyInto(out *BenchmarkLongContextResult) {
	*out = *in
	if in.KeysExpected != nil {
		in, out := &in.KeysExpected, &out.KeysExpected
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.KeysMatched != nil {
		in, out := &in.KeysMatched, &out.KeysMatched
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
}

func (in *BenchmarkPerfResult) DeepCopy() *BenchmarkPerfResult {
	if in == nil {
		return nil
	}
	out := new(BenchmarkPerfResult)
	in.DeepCopyInto(out)
	return out
}

func (in *BenchmarkQualityResult) DeepCopyInto(out *BenchmarkQualityResult) {
	*out = *in
	if in.Categories != nil {
		in, out := &in.Categories, &out.Categories
		*out = make(map[string]BenchmarkCategoryScore, len(*in))
		for k, v := range *in {
			(*out)[k] = v
		}
	}
	if in.Cases != nil {
		in, out := &in.Cases, &out.Cases
		*out = make([]BenchmarkQualityCaseResult, len(*in))
		copy(*out, *in)
	}
}

func (in *BenchmarkQualityResult) DeepCopy() *BenchmarkQualityResult {
	if in == nil {
		return nil
	}
	out := new(BenchmarkQualityResult)
	in.DeepCopyInto(out)
	return out
}

func (in *ModelBenchmarkStatus) DeepCopyInto(out *ModelBenchmarkStatus) {
	*out = *in
	if in.Hardware != nil {
		in, out := &in.Hardware, &out.Hardware
		*out = new(BenchmarkHardwareSnapshot)
		**out = **in
	}
	if in.Performance != nil {
		in, out := &in.Performance, &out.Performance
		*out = new(BenchmarkPerfResult)
		(*in).DeepCopyInto(*out)
	}
	if in.LongContext != nil {
		in, out := &in.LongContext, &out.LongContext
		*out = new(BenchmarkLongContextResult)
		(*in).DeepCopyInto(*out)
	}
	if in.KVCache != nil {
		in, out := &in.KVCache, &out.KVCache
		*out = new(BenchmarkKVCacheResult)
		(*in).DeepCopyInto(*out)
	}
	if in.Workload != nil {
		in, out := &in.Workload, &out.Workload
		*out = new(BenchmarkWorkloadResult)
		**out = **in
	}
	if in.Artifacts != nil {
		in, out := &in.Artifacts, &out.Artifacts
		*out = new(BenchmarkArtifactsStatus)
		**out = **in
	}
	if in.Quality != nil {
		in, out := &in.Quality, &out.Quality
		*out = new(BenchmarkQualityResult)
		(*in).DeepCopyInto(*out)
	}
	if in.StartedAt != nil {
		in, out := &in.StartedAt, &out.StartedAt
		*out = (*in).DeepCopy()
	}
	if in.CompletedAt != nil {
		in, out := &in.CompletedAt, &out.CompletedAt
		*out = (*in).DeepCopy()
	}
	if in.LastScheduledAt != nil {
		in, out := &in.LastScheduledAt, &out.LastScheduledAt
		*out = (*in).DeepCopy()
	}
	if in.NextScheduledAt != nil {
		in, out := &in.NextScheduledAt, &out.NextScheduledAt
		*out = (*in).DeepCopy()
	}
}

func (in *ModelBenchmarkStatus) DeepCopy() *ModelBenchmarkStatus {
	if in == nil {
		return nil
	}
	out := new(ModelBenchmarkStatus)
	in.DeepCopyInto(out)
	return out
}

func (in *ModelBenchmark) DeepCopyInto(out *ModelBenchmark) {
	*out = *in
	out.TypeMeta = in.TypeMeta
	in.ObjectMeta.DeepCopyInto(&out.ObjectMeta)
	in.Spec.DeepCopyInto(&out.Spec)
	in.Status.DeepCopyInto(&out.Status)
}

func (in *ModelBenchmark) DeepCopy() *ModelBenchmark {
	if in == nil {
		return nil
	}
	out := new(ModelBenchmark)
	in.DeepCopyInto(out)
	return out
}

func (in *ModelBenchmark) DeepCopyObject() runtime.Object {
	if c := in.DeepCopy(); c != nil {
		return c
	}
	return nil
}

func (in *ModelBenchmarkList) DeepCopyInto(out *ModelBenchmarkList) {
	*out = *in
	out.TypeMeta = in.TypeMeta
	in.ListMeta.DeepCopyInto(&out.ListMeta)
	if in.Items != nil {
		in, out := &in.Items, &out.Items
		*out = make([]ModelBenchmark, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
}

func (in *ModelBenchmarkList) DeepCopy() *ModelBenchmarkList {
	if in == nil {
		return nil
	}
	out := new(ModelBenchmarkList)
	in.DeepCopyInto(out)
	return out
}

func (in *ModelBenchmarkList) DeepCopyObject() runtime.Object {
	if c := in.DeepCopy(); c != nil {
		return c
	}
	return nil
}
