package agentmcp

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Metrics exposes the Prometheus anomaly and health telemetry documented in
// docs/runbooks/agent-cosigner-and-ops.md. All recorder methods are nil-safe.
type Metrics struct {
	KMSSignErrors        *prometheus.CounterVec
	KMSSignDuration      prometheus.Histogram
	TxFilterBlocked      *prometheus.CounterVec
	GuardrailRefusals    *prometheus.CounterVec
	SpendingCapExhausted *prometheus.CounterVec
	MCPRequests          *prometheus.CounterVec
	AutonomousSends      *prometheus.CounterVec
}

// NewMetrics constructs and optionally registers External AI Agent telemetry
// against reg (pass nil in tests to construct unregistered metrics).
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		KMSSignErrors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "loyal_agent_kms_sign_errors_total",
			Help: "Total AWS KMS Ed25519 co-signer signing failures.",
		}, []string{"operation"}),
		KMSSignDuration: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "loyal_agent_kms_sign_duration_seconds",
			Help:    "Latency distribution of AWS KMS Ed25519 co-signing calls.",
			Buckets: []float64{0.025, 0.05, 0.1, 0.25, 0.5, 1.0, 1.5, 3.0, 5.0},
		}),
		TxFilterBlocked: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "loyal_agent_tx_filter_blocked_total",
			Help: "Total Vault 0 instructions rejected by the hard security filter.",
		}, []string{"code"}),
		GuardrailRefusals: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "loyal_agent_guardrail_refusals_total",
			Help: "Total internal move refusals by fee_guard / churn guardrails.",
		}, []string{"code"}),
		SpendingCapExhausted: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "loyal_agent_spending_cap_exhausted_total",
			Help: "Total autonomous send attempts that hit a daily spending cap and fell back to human approval.",
		}, []string{"policy_kind"}),
		MCPRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "loyal_agent_mcp_requests_total",
			Help: "Total MCP tool invocations partitioned by tool and outcome.",
		}, []string{"tool", "outcome"}),
		AutonomousSends: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "loyal_agent_autonomous_sends_total",
			Help: "Total autonomous Vault 0 SpendingLimit sends partitioned by policy kind and outcome.",
		}, []string{"policy_kind", "outcome"}),
	}
	if reg != nil {
		reg.MustRegister(
			m.KMSSignErrors,
			m.KMSSignDuration,
			m.TxFilterBlocked,
			m.GuardrailRefusals,
			m.SpendingCapExhausted,
			m.MCPRequests,
			m.AutonomousSends,
		)
	}
	return m
}

func (m *Metrics) ObserveKMSSign(operation string, dur time.Duration, err error) {
	if m == nil {
		return
	}
	m.KMSSignDuration.Observe(dur.Seconds())
	if err != nil {
		m.KMSSignErrors.WithLabelValues(operation).Inc()
	}
}

func (m *Metrics) IncTxFilterBlocked(code string) {
	if m == nil {
		return
	}
	if code == "" {
		code = "unknown"
	}
	m.TxFilterBlocked.WithLabelValues(code).Inc()
}

func (m *Metrics) IncGuardrailRefusal(code string) {
	if m == nil {
		return
	}
	if code == "" {
		code = "unknown"
	}
	m.GuardrailRefusals.WithLabelValues(code).Inc()
}

func (m *Metrics) IncSpendingCapExhausted(policyKind string) {
	if m == nil {
		return
	}
	if policyKind == "" {
		policyKind = "unknown"
	}
	m.SpendingCapExhausted.WithLabelValues(policyKind).Inc()
}

func (m *Metrics) IncMCPRequest(tool, outcome string) {
	if m == nil {
		return
	}
	m.MCPRequests.WithLabelValues(tool, outcome).Inc()
}

func (m *Metrics) IncAutonomousSend(policyKind, outcome string) {
	if m == nil {
		return
	}
	m.AutonomousSends.WithLabelValues(policyKind, outcome).Inc()
}
