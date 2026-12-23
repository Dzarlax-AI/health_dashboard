package ai

// USD per million input, cached input and output tokens: an estimate for the
// private journal, not a billing receipt. Each tariff label carries the date of
// its snapshot. Cache writes are not priced, because Health sends no cache
// marks.
const (
	// The experimental cmd/internal/insightprobe rates.
	tariffInsightProbe = "insightprobe-2026-12-15"
	tariffClaude       = "claude-2026-12-23"
)

type modelPrice struct {
	input, cached, output float64
	// maxInputTokens bounds the prompt size the rates hold for; 0 means any.
	maxInputTokens int64
	tariff         string
}

var modelPrices = map[[2]string]modelPrice{
	{ProviderOpenAI, "gpt-6-luna"}:           {input: .10, cached: .01, output: .50, tariff: tariffInsightProbe},
	{ProviderOpenAI, "gpt-6.1-terra"}:        {input: 1, cached: .05, output: 5, tariff: tariffInsightProbe},
	{ProviderOpenAI, "gpt-6.2-sol"}:          {input: 2, cached: .10, output: 10, tariff: tariffInsightProbe},
	{ProviderGemini, "gemini-4-hydrogen"}:    {input: 1.5, cached: .075, output: 7.5, tariff: tariffInsightProbe},
	{ProviderAnthropic, "claude-haiku-5-5"}:  {input: .10, cached: .01, output: .50, maxInputTokens: 100_000, tariff: tariffClaude},
	{ProviderAnthropic, "claude-sonnet-5-6"}: {input: 2, cached: .10, output: 10, tariff: tariffClaude},
}

// priceFor returns false for an unknown model or a prompt outside its rates.
func priceFor(provider, model string, inputTokens int64) (modelPrice, bool) {
	price, ok := modelPrices[[2]string{provider, model}]
	if !ok || price.maxInputTokens > 0 && inputTokens > price.maxInputTokens {
		return modelPrice{}, false
	}
	return price, true
}

// estimateCost prices one request from its usage.
func estimateCost(provider, model string, r GenerationResult) (cost float64, tariff string, ok bool) {
	if r.InputTokens <= 0 || r.OutputTokens <= 0 || r.CachedInputTokens < 0 || r.CachedInputTokens > r.InputTokens {
		return 0, "", false
	}
	price, ok := priceFor(provider, model, r.InputTokens)
	if !ok {
		return 0, "", false
	}
	cost = (float64(r.InputTokens-r.CachedInputTokens)*price.input + float64(r.CachedInputTokens)*price.cached + float64(r.OutputTokens)*price.output) / 1e6
	return cost, price.tariff, true
}
