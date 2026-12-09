package types

import (
	"fmt"
	"time"
)

type AdlRiskLevel string

const (
	AdlRiskLevelLow           AdlRiskLevel = "LOW"
	AdlRiskLevelMiddle        AdlRiskLevel = "MIDDLE"
	AdlRiskLevelHigh          AdlRiskLevel = "HIGH"
	AdlRiskLevelExtremelyHigh AdlRiskLevel = "EXTREMELY_HIGH"
)

type AdlRisk struct {
	Symbol     string
	RiskLevel  AdlRiskLevel
	UpdateTime time.Time
}

func (r *AdlRisk) String() string {
	return fmt.Sprintf(
		"AdlRisk{Symbol: %s, AdlRisk: %s, UpdateTime: %s}",
		r.Symbol, r.RiskLevel, r.UpdateTime.Format(time.RFC3339),
	)
}
