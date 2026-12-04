package metrics

import (
	"fmt"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
)

// compositeContributor is llmsm_composite_contributor.
var compositeContributor *prometheus.GaugeVec

// registerCompositeMetrics creates and registers the composite's contributor
// gauge. Called from InitMetrics, after controllerInstance is set.
func registerCompositeMetrics(registry prometheus.Registerer) error {
	labels := []string{constants.LabelNamespace, constants.LabelModelName, constants.LabelVariantName, constants.LabelAnalyzerName}
	if controllerInstance != "" {
		labels = append(labels, constants.LabelControllerInstance)
	}
	compositeContributor = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: constants.LLMSMCompositeContributor,
		Help: "1 when the analyzer's need was among those the composite chose the variant's replicas from this " +
			"cycle (the decision path is in the composite-contributors log line), 0 when the policy lists the " +
			"analyzer and it did not: no reading this cycle, no figure for the variant, or past its staleness " +
			"grace. One series per variant and listed analyzer; the observe-only slo analyzer is never listed.",
	}, labels)
	if err := registry.Register(compositeContributor); err != nil {
		return fmt.Errorf("failed to register %s: %w", constants.LLMSMCompositeContributor, err)
	}
	return nil
}

// compositeContributorLabels is one series' label set.
func compositeContributorLabels(namespace, modelID, variantName, analyzer string) prometheus.Labels {
	labels := prometheus.Labels{
		constants.LabelNamespace:    namespace,
		constants.LabelModelName:    modelID,
		constants.LabelVariantName:  variantName,
		constants.LabelAnalyzerName: analyzer,
	}
	if controllerInstance != "" {
		labels[constants.LabelControllerInstance] = controllerInstance
	}
	return labels
}

// RecordCompositeContributor publishes whether analyzer sized variantName's
// composite need this cycle. Nil-guarded so tests that never call
// InitMetrics are a no-op.
func (m *MetricsEmitter) RecordCompositeContributor(namespace, modelID, variantName, analyzer string, contributed bool) {
	if compositeContributor == nil {
		return
	}
	compositeContributor.With(compositeContributorLabels(namespace, modelID, variantName, analyzer)).Set(boolValue(contributed))
}

// DeleteCompositeContributor removes one variant's series for analyzer.
func (m *MetricsEmitter) DeleteCompositeContributor(namespace, modelID, variantName, analyzer string) {
	if compositeContributor == nil {
		return
	}
	compositeContributor.Delete(compositeContributorLabels(namespace, modelID, variantName, analyzer))
}

// DeleteCompositeContributorsForModel removes every contributor series of a
// model instance. Used when a model stops being reconciled.
func (m *MetricsEmitter) DeleteCompositeContributorsForModel(namespace, modelID string) {
	if compositeContributor == nil {
		return
	}
	compositeContributor.DeletePartialMatch(prometheus.Labels{
		constants.LabelNamespace: namespace,
		constants.LabelModelName: modelID,
	})
}
