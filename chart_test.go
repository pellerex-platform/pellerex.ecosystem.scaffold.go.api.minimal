package main

import (
	"fmt"
	"maps"
	"os"
	"strings"
	"testing"
	"text/template"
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

	appContainer := podSpecList(t, chart, "containers")

	if !strings.Contains(appContainer, "            - name: app-tmp\n              mountPath: /tmp\n") {
		t.Error("the app container does not mount the app-tmp volume at /tmp")
	}

	declaredBeforeTheCollectorSwitch := "      volumes:\n        - name: log-storage\n          emptyDir: {}\n        - name: app-tmp\n          emptyDir: {}\n        {{- if .Values.otelCollector.enabled }}\n"
	if !strings.Contains(chart, declaredBeforeTheCollectorSwitch) {
		t.Error("the chart does not declare the app-tmp volume as an emptyDir outside the collector switch")
	}
}

// podSpecList returns one list of the pod's spec in the chart ("containers" or
// "initContainers"): its own line and every line under it, up to the next setting
// of the pod's spec. A Helm line or a comment at the pod's spec level does not end it.
func podSpecList(t *testing.T, chart string, list string) string {
	t.Helper()
	_, rest, found := strings.Cut(chart, "\n      "+list+":\n")
	if !found {
		t.Fatalf("the pod's spec has no %s", list)
	}

	block := []string{"      " + list + ":"}
	for _, line := range strings.Split(rest, "\n") {
		trimmed := strings.TrimLeft(line, " ")
		atSpecLevel := len(line)-len(trimmed) <= 6
		if atSpecLevel && trimmed != "" && !strings.HasPrefix(trimmed, "{{") && !strings.HasPrefix(trimmed, "#") {
			break
		}
		block = append(block, line)
	}
	return strings.Join(block, "\n") + "\n"
}

// When a pod stops, the app sends its last records to the collector as it stops.
// The collector is a sidecar the cluster manages (an init container that keeps
// running, restartPolicy Always), so the cluster tells it to stop only once the app
// has stopped, and those records still reach the monitor. A second container beside
// the app would be told to stop at the same moment, and they would be lost.
func TestCollector_StopsAfterTheApp_WhenAPodStops(t *testing.T) {
	content, err := os.ReadFile("infrastructure/Helm/templates/deployment.yaml")
	if err != nil {
		t.Fatalf("cannot read the chart: %v", err)
	}
	chart := string(content)

	sidecars := podSpecList(t, chart, "initContainers")
	if !strings.HasPrefix(sidecars, "      initContainers:\n        - name: otel-collector\n") {
		t.Errorf("the collector is not the first of the pod's init containers:\n%s", sidecars)
	}
	if !strings.Contains(sidecars, "\n          restartPolicy: Always\n") {
		t.Errorf("the collector does not keep running beside the app (restartPolicy Always):\n%s", sidecars)
	}
	if found := strings.Count(chart, "restartPolicy:"); found != 1 {
		t.Errorf("the chart sets restartPolicy %d times, expected once, on the collector", found)
	}

	if strings.Contains(podSpecList(t, chart, "containers"), "- name: otel-collector\n") {
		t.Error("the collector still runs as a second container beside the app")
	}

	switchedOn := "      {{- if .Values.otelCollector.enabled }}\n"
	if !strings.Contains(chart, switchedOn) || strings.Index(chart, switchedOn) > strings.Index(chart, "\n      initContainers:\n") {
		t.Error("the collector's init container is not inside the otelCollector.enabled switch")
	}
}

// A leaving pod waits 15 seconds before the app is told to stop, so the front door
// stops sending to it first and the calls it holds finish, their records with them.
// The pod then has up to 120 seconds in all before Kubernetes stops it outright, as
// in the platform charts (the owner's A of 19 Dec 2026). The collector needs no wait
// of its own: the cluster tells it to stop only once the app has stopped.
func TestPod_WaitsBeforeTheAppIsToldToStop_WithThePlatformChartsStopTime(t *testing.T) {
	content, err := os.ReadFile("infrastructure/Helm/templates/deployment.yaml")
	if err != nil {
		t.Fatalf("cannot read the chart: %v", err)
	}
	chart := string(content)

	if found := strings.Count(chart, "terminationGracePeriodSeconds:"); found != 1 {
		t.Errorf("the chart sets terminationGracePeriodSeconds %d times, expected once", found)
	}
	if !strings.Contains(chart, "\n      terminationGracePeriodSeconds: 120\n") {
		t.Error("the pod's spec does not give the pod 120 seconds in all to leave")
	}

	wait := "          lifecycle:\n            preStop:\n              sleep:\n                seconds: 15\n"
	if !strings.Contains(podSpecList(t, chart, "containers"), wait) {
		t.Error("the app container does not wait 15 seconds before it is told to stop")
	}
	if strings.Contains(podSpecList(t, chart, "initContainers"), "preStop:") {
		t.Error("the collector waits before it stops, where the cluster already stops it after the app")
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

// Kubernetes allows 63 characters in the name of a volume and of a container. The
// vault's volume has a fixed name, as it only has to be unique in the app's own pod,
// and the container's name is cut. The app here has 40 characters, and its app space too.
func TestNames_FitWhatKubernetesAllows_WhenTheAppAndItsAppSpaceHaveLongNames(t *testing.T) {
	const longestName = 63
	longAppName := strings.Repeat("a", 40) + "-" + strings.Repeat("b", 40)

	for _, environment := range []string{"production", "staging", "qualityassurance"} {
		values, err := os.ReadFile("infrastructure/Helm/values." + environment + ".yaml")
		if err != nil {
			t.Fatalf("cannot read the %s values file: %v", environment, err)
		}

		vaultVolumeNames := 0
		for _, line := range strings.Split(strings.ReplaceAll(string(values), "RepoUniqueNormalisedIdentifier", longAppName), "\n") {
			name, found := strings.CutPrefix(strings.TrimSpace(line), "- name: ")
			name = strings.Trim(name, `"`)
			if found && len(name) > longestName {
				t.Errorf("the %s values file has the name %s, of %d characters", environment, name, len(name))
			}
			if found && name == "keyvault-volume" {
				vaultVolumeNames++
			}
		}
		if vaultVolumeNames != 2 {
			t.Errorf("the %s values file names the vault's volume %d times, expected 2: the volume and its mount", environment, vaultVolumeNames)
		}
	}

	chart, err := os.ReadFile("infrastructure/Helm/templates/deployment.yaml")
	if err != nil {
		t.Fatalf("cannot read the chart: %v", err)
	}
	if !strings.Contains(string(chart), "\n        - name: {{ .Chart.Name | trunc 63 | trimSuffix \"-\" }}\n") {
		t.Error("the app container's name is not cut to 63 characters")
	}
}

// The pod carries no Kubernetes token: the app and its collector never call the
// Kubernetes API, and the vault is read with the node's own identity
// (useVMManagedIdentity in the secret-provider-class files). The setting sits in the
// pod's spec, before its containers, and nothing in the chart turns it back on.
func TestPod_CarriesNoKubernetesToken_WhenTheChartDeploysIt(t *testing.T) {
	content, err := os.ReadFile("infrastructure/Helm/templates/deployment.yaml")
	if err != nil {
		t.Fatalf("cannot read the chart: %v", err)
	}
	chart := string(content)

	setting := "\n      automountServiceAccountToken: false\n"
	podSpec := strings.Index(chart, "\n    spec:\n")
	at := strings.Index(chart, setting)
	containers := strings.Index(chart, "\n      containers:\n")
	if at < 0 || podSpec < 0 || containers < 0 || at < podSpec || at > containers {
		t.Error("the pod's spec does not say automountServiceAccountToken: false before its containers")
	}
	if found := strings.Count(chart, "automountServiceAccountToken:"); found != 1 {
		t.Errorf("the chart sets automountServiceAccountToken %d times, expected once", found)
	}
}

// renderCollectorConfig renders the collector's ConfigMap template for one connection
// setting, as the Helm template command does, and returns its config.yaml. Helm's
// include and nindent only fill the ConfigMap's name and labels, so they give nothing
// here, and contains takes Helm's order: the text to find, then the text to look in.
func renderCollectorConfig(t *testing.T, connectionString string) string {
	t.Helper()
	content, err := os.ReadFile("infrastructure/Helm/templates/otel-collector-configmap.yaml")
	if err != nil {
		t.Fatalf("cannot read the collector's ConfigMap template: %v", err)
	}

	helmFunctions := template.FuncMap{
		"include":  func(string, any) string { return "" },
		"nindent":  func(int, string) string { return "" },
		"contains": func(text string, within string) bool { return strings.Contains(within, text) },
	}
	configMap, err := template.New("otel-collector-configmap").Funcs(helmFunctions).Parse(string(content))
	if err != nil {
		t.Fatalf("the collector's ConfigMap template does not parse: %v", err)
	}

	values := map[string]any{"Values": map[string]any{"otelCollector": map[string]any{"enabled": true, "connectionString": connectionString}}}
	var rendered strings.Builder
	if err := configMap.Execute(&rendered, values); err != nil {
		t.Fatalf("cannot render the collector's ConfigMap: %v", err)
	}

	_, config, found := strings.Cut(rendered.String(), "  config.yaml: |\n")
	if !found {
		t.Fatalf("the collector's ConfigMap has no config.yaml:\n%s", rendered.String())
	}
	return config
}

// An app made with the monitoring step gets its connection string, and its collector
// sends the app's traces, metrics and logs to Azure Monitor with it.
func TestCollector_SendsTracesMetricsAndLogsToAzureMonitor_WhenTheAppHasAMonitoringConnection(t *testing.T) {
	config := renderCollectorConfig(t, "InstrumentationKey=00000000-0000-0000-0000-000000000000;IngestionEndpoint=https://australiaeast-1.in.applicationinsights.azure.com/;LiveEndpoint=https://australiaeast.livediagnostics.monitor.azure.com/")

	exporter := "    exporters:\n      azure_monitor:\n        connection_string: \"${env:APPLICATIONINSIGHTS_CONNECTION_STRING}\"\n    service:\n"
	if !strings.Contains(config, exporter) {
		t.Errorf("the collector has no azure_monitor exporter reading the connection string, its config is\n%s", config)
	}
	if found := strings.Count(config, "exporters: [azure_monitor]\n"); found != 3 {
		t.Errorf("%d of the 3 pipelines send to Azure Monitor, its config is\n%s", found, config)
	}
	// The exporter batches what it sends itself, so a batch processor in front of it would
	// batch everything twice.
	if strings.Contains(config, "processors") {
		t.Errorf("the collector still has a processor in front of the exporter, its config is\n%s", config)
	}
}

// An app made without the monitoring step gets a placeholder from EngineeringOps in
// place of the connection string, which the azure_monitor exporter refuses, so the
// collector would stop at every start. Its collector gets the nop exporter instead:
// it starts, takes what the app sends and keeps none of it.
func TestCollector_StartsAndKeepsNothing_WhenTheAppIsMadeWithoutMonitoring(t *testing.T) {
	for _, environment := range []string{"production", "staging", "qualityassurance"} {
		config := renderCollectorConfig(t, "<"+environment+"-connection-string-placeholder>")

		if strings.Contains(config, "azure_monitor") || strings.Contains(config, "azuremonitor") {
			t.Errorf("in %s the collector still names the Azure Monitor exporter, its config is\n%s", environment, config)
		}
		if !strings.Contains(config, "    exporters:\n      nop: {}\n    service:\n") {
			t.Errorf("in %s the collector has no nop exporter, its config is\n%s", environment, config)
		}
		if found := strings.Count(config, "exporters: [nop]\n"); found != 3 {
			t.Errorf("in %s %d of the 3 pipelines go to the nop exporter, its config is\n%s", environment, found, config)
		}
	}
}

// The collector of every environment is 0.167.0 or later, the first release whose Azure
// Monitor exporter sends what it still holds when the collector stops (upstream fix
// 53592). An earlier release loses the app's last records, or crashes, as it stops,
// even when it stops after the app.
func TestCollector_IsAReleaseThatSendsWhatItHoldsWhenItStops_InEveryEnvironment(t *testing.T) {
	for _, environment := range []string{"production", "staging", "qualityassurance"} {
		content, err := os.ReadFile("infrastructure/Helm/values." + environment + ".yaml")
		if err != nil {
			t.Fatalf("cannot read the %s values file: %v", environment, err)
		}

		_, rest, found := strings.Cut(string(content), "  image: \"otel/opentelemetry-collector-contrib:")
		if !found {
			t.Fatalf("the %s values file names no collector image", environment)
		}
		version, _, _ := strings.Cut(rest, "\"")
		var major, minor, patch int
		if _, err := fmt.Sscanf(version, "%d.%d.%d", &major, &minor, &patch); err != nil {
			t.Fatalf("the %s collector image has the version %q, not major.minor.patch", environment, version)
		}
		if major == 0 && minor < 167 {
			t.Errorf("the %s collector is %s, expected 0.167.0 or later", environment, version)
		}
	}
}

// renderAppSettings renders the app container's OpenTelemetry settings from the chart,
// the lines between its env: and the values files' own env list, as the Helm template
// command does, for one node collector address and collector switch.
func renderAppSettings(t *testing.T, nodeCollectorEndpoint string, collectorBesideTheApp bool) string {
	t.Helper()
	content, err := os.ReadFile("infrastructure/Helm/templates/deployment.yaml")
	if err != nil {
		t.Fatalf("cannot read the chart: %v", err)
	}
	_, rest, found := strings.Cut(podSpecList(t, string(content), "containers"), "\n          env:\n")
	if !found {
		t.Fatal("the app container has no env")
	}
	settings, _, found := strings.Cut(rest, "            {{- range $k, $v := .Values.env }}")
	if !found {
		t.Fatal("the app container's env does not end with the values files' env list")
	}

	helmFunctions := template.FuncMap{"quote": func(value string) string { return fmt.Sprintf("%q", value) }}
	parsed, err := template.New("app-settings").Funcs(helmFunctions).Parse(settings)
	if err != nil {
		t.Fatalf("the app container's OpenTelemetry settings do not parse: %v", err)
	}
	values := map[string]any{"Values": map[string]any{
		"nodeCollectorEndpoint": nodeCollectorEndpoint,
		"otelCollector":         map[string]any{"enabled": collectorBesideTheApp},
	}}
	var rendered strings.Builder
	if err := parsed.Execute(&rendered, values); err != nil {
		t.Fatalf("cannot render the app container's OpenTelemetry settings: %v", err)
	}
	return rendered.String()
}

// The app sends its traces and log lines to the shard's node collector, over gRPC, only on
// a shard that names one. Every values file leaves the address empty, so every pod keeps
// sending to the collector beside it, exactly as before; the AWS values name it.
func TestAppSendsToTheNodeCollectorOverGRPC_OnlyWhenTheShardNamesOne(t *testing.T) {
	for _, environment := range []string{"production", "staging", "qualityassurance"} {
		content, err := os.ReadFile("infrastructure/Helm/values." + environment + ".yaml")
		if err != nil {
			t.Fatalf("cannot read the %s values file: %v", environment, err)
		}
		if found := strings.Count(string(content), "\nnodeCollectorEndpoint: \"\"\n"); found != 1 {
			t.Errorf("the %s values file leaves nodeCollectorEndpoint empty %d times, expected once", environment, found)
		}
	}

	toTheNodeCollector := "            - name: OTEL_EXPORTER_OTLP_ENDPOINT\n              value: \"http://customer-apps-collector.monitoring:4317\"\n" +
		"            - name: OTEL_EXPORTER_OTLP_PROTOCOL\n              value: \"grpc\"\n"
	toTheCollectorBesideTheApp := "            - name: OTEL_EXPORTER_OTLP_ENDPOINT\n              value: \"http://localhost:4318\"\n"

	named := renderAppSettings(t, "http://customer-apps-collector.monitoring:4317", true)
	if !strings.Contains(named, toTheNodeCollector) || strings.Contains(named, "localhost:4318") {
		t.Errorf("with the node collector named, the app is not pointed at it over gRPC alone:\n%s", named)
	}

	notNamed := renderAppSettings(t, "", true)
	if !strings.Contains(notNamed, toTheCollectorBesideTheApp) || strings.Contains(notNamed, "OTEL_EXPORTER_OTLP_PROTOCOL") {
		t.Errorf("with no node collector named, the app is not pointed at the collector beside it as before:\n%s", notNamed)
	}

	if neither := renderAppSettings(t, "", false); strings.Contains(neither, "OTEL_EXPORTER_OTLP") {
		t.Errorf("with no node collector named and the collector beside the app off, the app is still given an address:\n%s", neither)
	}
}

// The release file names what the cluster installs the app as, once for each
// environment. The setup fills the mark in with the app's own name, hyphens kept,
// so no two apps of an app space are installed under one name.
func TestApp_IsInstalledUnderANameOfItsOwn_WhenReleasedToEachEnvironment(t *testing.T) {
	content, err := os.ReadFile(".github/workflows/cd.yaml")
	if err != nil {
		t.Fatalf("cannot read the release file: %v", err)
	}

	installedNames := 0
	for line := range strings.Lines(string(content)) {
		setting := strings.TrimSpace(line)
		if !strings.HasPrefix(setting, "helm_release_name") {
			continue
		}
		installedNames++
		if expected := `helm_release_name: "<managed-service-name>-app"`; setting != expected {
			t.Errorf("the release file has the line %s, expected %s", setting, expected)
		}
	}

	if installedNames != 3 {
		t.Errorf("the release file names the app %d times, expected once for each of the 3 environments", installedNames)
	}
}
