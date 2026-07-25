package gateway

// Price is a model's USD price per 1000 tokens.
type Price struct {
	InputPer1K  float64
	OutputPer1K float64
}

// cost prices a usage record for a model. An unpriced model costs 0 — the token
// counts are still recorded, so a missing price never silently drops usage.
func cost(prices map[string]Price, model string, u Usage) float64 {
	p, ok := prices[model]
	if !ok {
		return 0
	}
	return float64(u.PromptTokens)/1000*p.InputPer1K + float64(u.CompletionTokens)/1000*p.OutputPer1K
}
