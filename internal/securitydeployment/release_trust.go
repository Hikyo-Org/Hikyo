package securitydeployment

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	corev1 "k8s.io/api/core/v1"
)

// ServerReleaseTrust reads the release trust the serving ECS task definition or
// Deployment pod template declares, so a host coordinator can refuse to be
// weaker. A setting whose value the declaration does not carry is an error,
// never compat. A variable the declaration does not mention is unset.
func (e *Executor) ServerReleaseTrust(ctx context.Context) (releasetrust.ReleaseTrustSettings, error) {
	var none releasetrust.ReleaseTrustSettings
	switch e.c.Kind {
	case ECS:
		service, err := e.ecsService(ctx)
		if err != nil {
			return none, fmt.Errorf("read the server's ECS service: %w", err)
		}
		definition, err := e.ecsDefinition(ctx, service.TaskDefinition)
		if err != nil {
			return none, fmt.Errorf("read the server's ECS task definition: %w", err)
		}
		return ecsReleaseTrust(definition.Container)
	case Kubernetes:
		deployment, err := e.deployment(ctx)
		if err != nil {
			return none, fmt.Errorf("read the server's Deployment: %w", err)
		}
		for _, container := range deployment.Spec.Template.Spec.Containers {
			if container.Name == e.c.Kubernetes.Container {
				return podReleaseTrust(container)
			}
		}
	}
	return none, ErrUnsupported
}

func ecsReleaseTrust(container ecsContainerDefinition) (releasetrust.ReleaseTrustSettings, error) {
	values := map[string]string{}
	for _, variable := range container.Environment {
		values[variable.Name] = variable.Value
	}
	var referenced []string
	for _, secret := range container.Secrets {
		referenced = append(referenced, secret.Name)
	}
	return declaredReleaseTrust(values, func(key string) bool { return slices.Contains(referenced, key) })
}

func podReleaseTrust(container corev1.Container) (releasetrust.ReleaseTrustSettings, error) {
	values := map[string]string{}
	referenced := map[string]bool{}
	for _, variable := range container.Env {
		values[variable.Name] = variable.Value
		referenced[variable.Name] = variable.ValueFrom != nil
	}
	return declaredReleaseTrust(values, func(key string) bool {
		if _, explicit := values[key]; explicit {
			return referenced[key]
		}
		// An envFrom source may set any name that starts with its prefix, and an
		// env entry would override it.
		return slices.ContainsFunc(container.EnvFrom, func(source corev1.EnvFromSource) bool { return strings.HasPrefix(key, source.Prefix) })
	})
}

// declaredReleaseTrust refuses every setting that cannot be read, naming them
// all at once. "$" may be expanded by the platform, so it is not literal either.
func declaredReleaseTrust(values map[string]string, referenced func(string) bool) (releasetrust.ReleaseTrustSettings, error) {
	var unreadable []string
	for _, key := range releasetrust.ReleaseTrustKeys {
		if referenced(key) || strings.Contains(values[key], "$") {
			unreadable = append(unreadable, key)
		}
	}
	if len(unreadable) != 0 {
		return releasetrust.ReleaseTrustSettings{}, fmt.Errorf("cannot compare the server's release trust with the coordinator's: the server takes %s from a secret, config map or other reference; declare each as a literal value without a dollar sign in the server container's env (environment on ECS). An empty value, or compat for HIKYO_RELEASE_TRUST, stands for the default, and then the two are compared", strings.Join(unreadable, ", "))
	}
	return releasetrust.ReleaseTrustSettingsFrom(func(key string) string { return values[key] }), nil
}
