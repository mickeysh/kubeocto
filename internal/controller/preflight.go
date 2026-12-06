package controller

import (
	"context"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/kubeocto/kubeocto/api/v1alpha1"
	"github.com/kubeocto/kubeocto/internal/domain"
)

// Type aliases preserved for controller callers and tests; canonical implementation lives in internal/domain.
type PreFlightCheck = domain.PreFlightCheck
type PreFlightResult = domain.PreFlightResult

func RunPreFlight(ctx context.Context, c client.Client, model *v1alpha1.Model) PreFlightResult {
	return domain.RunPreFlight(ctx, c, model)
}

func InspectPodWarnings(ctx context.Context, c client.Client, ns, depName string) (reason, message string, firstSeen time.Time) {
	return domain.InspectPodWarnings(ctx, c, ns, depName)
}
