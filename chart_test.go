package main

import (
	"maps"
	"os"
	"strings"
	"testing"
)

// probeSettings reads one Kubernetes check of the chart's app container: every
// "key: value" line under it, with the nesting dropped ("path", "periodSeconds").
// The chart is a Helm template, not plain YAML, so it is read as text.
func probeSettings(t *testing.T, chart string, probe string) map[string]string {
	t.Helper()
	settings := map[string]string{}
	lines := strings.Split(chart, "\n")
	for index, line := range lines {
		if strings.TrimSpace(line) != probe+":" {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		for _, setting := range lines[index+1:] {
			if len(setting)-len(strings.TrimLeft(setting, " ")) <= indent {
				break
			}
			key, value, found := strings.Cut(strings.TrimSpace(setting), ":")
			if found && strings.TrimSpace(value) != "" {
				settings[key] = strings.TrimSpace(value)
			}
		}
		return settings
	}
	t.Fatalf("the chart has no %s", probe)
	return nil
}

// The chart's Kubernetes checks act on the health test, which runs once a minute:
// out of traffic after two failed tests, restarted after five, about 5 minutes,
// and an answer that takes over 5 seconds counts as failed.
func TestChartChecksActOnTheHealthTestAtTheTwoSpeeds(t *testing.T) {
	content, err := os.ReadFile("infrastructure/Helm/templates/deployment.yaml")
	if err != nil {
		t.Fatalf("cannot read the chart: %v", err)
	}
	chart := string(content)

	expected := map[string]map[string]string{
		"startupProbe":   {"path": "/health/startup", "port": "http", "periodSeconds": "5", "failureThreshold": "24"},
		"readinessProbe": {"path": "/health/ready", "port": "http", "periodSeconds": "60", "timeoutSeconds": "5", "failureThreshold": "2"},
		"livenessProbe":  {"path": "/health/live", "port": "http", "periodSeconds": "60", "timeoutSeconds": "5", "failureThreshold": "5"},
	}

	for probe, settings := range expected {
		found := probeSettings(t, chart, probe)
		if len(found) != len(settings) {
			t.Errorf("%s has the settings %v, expected %v", probe, found, settings)
		}
		for key, value := range settings {
			if found[key] != value {
				t.Errorf("%s has %s %q, expected %q", probe, key, found[key], value)
			}
		}
	}
}

// appContainerSizes returns the resources block at the top of a values file: the
// sizes of the app container. The collector sidecar's own block sits indented
// under otelCollector, so it is not read.
func appContainerSizes(t *testing.T, values string) string {
	t.Helper()
	lines := strings.Split(values, "\n")
	for index, line := range lines {
		if line != "resources:" {
			continue
		}

		block := []string{line}
		for _, setting := range lines[index+1:] {
			if !strings.HasPrefix(setting, " ") {
				break
			}
			block = append(block, setting)
		}

		return strings.Join(block, "\n")
	}

	t.Fatal("the values file has no resources block for the app container")
	return ""
}

// The app container declares what it asks for, so the cluster places it on a node
// with room and counts it in its billing slot. In production its memory limit is
// twice the ask; the test and staging areas, which the rate card does not bill
// (BILL-D4), ask for less and keep the same limit (the owner's ask of 1 Dec 2026).
// It has no processor limit, so a busy app is slowed only when its node is busy.
func TestAppContainer_DeclaresItsSizes_WhenTheChartDeploysIt(t *testing.T) {
	expected := map[string]string{
		"production":       "resources:\n  requests:\n    cpu: 50m\n    memory: 384Mi\n  limits:\n    memory: 768Mi",
		"staging":          "resources:\n  requests:\n    cpu: 10m\n    memory: 64Mi\n  limits:\n    memory: 256Mi",
		"qualityassurance": "resources:\n  requests:\n    cpu: 10m\n    memory: 64Mi\n  limits:\n    memory: 256Mi",
	}

	for environment, sizes := range expected {
		content, err := os.ReadFile("infrastructure/Helm/values." + environment + ".yaml")
		if err != nil {
			t.Fatalf("cannot read the %s values file: %v", environment, err)
		}

		if found := appContainerSizes(t, string(content)); found != sizes {
			t.Errorf("the %s values file declares the app container sizes\n%s\nexpected\n%s", environment, found, sizes)
		}
	}
}

// collectorSizes returns the resources block of the collector sidecar: the one
// indented under otelCollector in a values file.
func collectorSizes(t *testing.T, values string) string {
	t.Helper()
	lines := strings.Split(values, "\n")
	inCollector := false
	for index, line := range lines {
		if line == "otelCollector:" {
			inCollector = true
			continue
		}
		if !inCollector {
			continue
		}
		if line != "" && !strings.HasPrefix(line, " ") {
			break
		}
		if line != "  resources:" {
			continue
		}

		block := []string{line}
		for _, setting := range lines[index+1:] {
			if !strings.HasPrefix(setting, "    ") {
				break
			}
			block = append(block, setting)
		}

		return strings.Join(block, "\n")
	}

	t.Fatal("the values file has no resources block for the collector sidecar")
	return ""
}

// The collector sidecar declares its own sizes, which the cluster adds to the app
// container's: in production the app's 50m and the collector's 10m make the pod's
// 60m, a sixteenth of a processor core (the owner's A of 17 Dec 2026). The collector
// keeps its processor limit of 200m in every environment.
func TestCollectorSidecar_DeclaresItsSizes_WhenTheChartDeploysIt(t *testing.T) {
	sizes := "  resources:\n    requests:\n      cpu: 10m\n      memory: 64Mi\n    limits:\n      cpu: 200m\n      memory: 128Mi"

	for _, environment := range []string{"production", "staging", "qualityassurance"} {
		content, err := os.ReadFile("infrastructure/Helm/values." + environment + ".yaml")
		if err != nil {
			t.Fatalf("cannot read the %s values file: %v", environment, err)
		}

		if found := collectorSizes(t, string(content)); found != sizes {
			t.Errorf("the %s values file declares the collector sizes\n%s\nexpected\n%s", environment, found, sizes)
		}
	}
}

// The app container runs on a read-only disk, and gin writes an upload over 32 MB
// to a temporary file in /tmp. So the app container mounts its own writable /tmp
// (the collector sidecar has its own), and the chart declares it whether or not the
// collector is switched on.
func TestAppContainer_GetsAWritableTmpFolder_WhenTheChartDeploysIt(t *testing.T) {
	content, err := os.ReadFile("infrastructure/Helm/templates/deployment.yaml")
	if err != nil {
		t.Fatalf("cannot read the chart: %v", err)
	}
	chart := string(content)

	appContainer, _, found := strings.Cut(chart, "        - name: otel-collector\n")
	if !found {
		t.Fatal("the chart has no collector sidecar to tell the app container from")
	}

	if !strings.Contains(appContainer, "            - name: app-tmp\n              mountPath: /tmp\n") {
		t.Error("the app container does not mount the app-tmp volume at /tmp")
	}

	declaredBeforeTheCollectorSwitch := "      volumes:\n        - name: log-storage\n          emptyDir: {}\n        - name: app-tmp\n          emptyDir: {}\n        {{- if .Values.otelCollector.enabled }}\n"
	if !strings.Contains(chart, declaredBeforeTheCollectorSwitch) {
		t.Error("the chart does not declare the app-tmp volume as an emptyDir outside the collector switch")
	}
}

// autoscalingSettings returns the settings under autoscaling in a values file.
func autoscalingSettings(t *testing.T, values string) map[string]string {
	t.Helper()
	_, block, found := strings.Cut(values, "\nautoscaling:\n")
	if !found {
		t.Fatal("the values file has no autoscaling block")
	}

	settings := map[string]string{}
	for _, line := range strings.Split(block, "\n") {
		if !strings.HasPrefix(line, "  ") {
			break
		}
		key, value, _ := strings.Cut(strings.TrimSpace(line), ":")
		settings[key] = strings.TrimSpace(value)
	}
	return settings
}

// The autoscaler is off until the app's owner switches it on, since every copy in
// production counts on the app's bill. Its fewest copies are the copies the app runs
// with it off, so switching it on never takes a copy away.
func TestAutoscaler_IsOffAndNeverBelowTheCopiesTheAppRuns_InEveryEnvironment(t *testing.T) {
	copies := map[string]string{"production": "2", "staging": "1", "qualityassurance": "1"}

	for environment, fewest := range copies {
		content, err := os.ReadFile("infrastructure/Helm/values." + environment + ".yaml")
		if err != nil {
			t.Fatalf("cannot read the %s values file: %v", environment, err)
		}
		values := string(content)

		if !strings.HasPrefix(values, "replicaCount: "+fewest+"\n") {
			t.Errorf("the %s values file does not run %s copies", environment, fewest)
		}

		expected := map[string]string{"enabled": "false", "minReplicas": fewest, "maxReplicas": "4", "targetCPUAverageValue": "150m"}
		if found := autoscalingSettings(t, values); !maps.Equal(found, expected) {
			t.Errorf("the %s values file has the autoscaling settings %v, expected %v", environment, found, expected)
		}
	}
}

// The autoscaler's template reads every autoscaling setting in the values files, so
// none of them is ignored.
func TestAutoscaler_ActsOnEverySettingTheValuesFilesGiveIt(t *testing.T) {
	autoscaler, err := os.ReadFile("infrastructure/Helm/templates/hpa.yaml")
	if err != nil {
		t.Fatalf("cannot read the autoscaler's template: %v", err)
	}
	values, err := os.ReadFile("infrastructure/Helm/values.production.yaml")
	if err != nil {
		t.Fatalf("cannot read the production values file: %v", err)
	}

	for setting := range autoscalingSettings(t, string(values)) {
		if !strings.Contains(string(autoscaler), ".Values.autoscaling."+setting+" }}") {
			t.Errorf("the autoscaler's template does not read autoscaling.%s", setting)
		}
	}
}
