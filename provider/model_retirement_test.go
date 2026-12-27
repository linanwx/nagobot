package provider

import (
	"strings"
	"testing"
)

func TestRetiredModelsAreNotRegistered(t *testing.T) {
	cases := []struct {
		provider string
		model    string
	}{
		{"openrouter", "qwen/qwen3.6-plus:free"},
		{"openrouter", "x-ai/grok-4.1-fast"},
		{"openrouter", "xiaomi/mimo-v2-pro"},
		{"openrouter", "xiaomi/mimo-v2-omni"},
		{"openrouter", "z-ai/glm-5.1"},
		{"openrouter", "z-ai/glm-5-turbo"},
		{"openrouter", "z-ai/glm-5"},
		{"openrouter", "minimax/minimax-m2.5"},
		{"openrouter", "minimax/minimax-m2.7"},
		{"zhipu-cn", "glm-5"},
		{"zhipu-cn", "glm-5.1"},
		{"zhipu-cn", "glm-5-turbo"},
		{"zhipu-global", "glm-5"},
		{"zhipu-global", "glm-5.1"},
		{"zhipu-global", "glm-5-turbo"},
		{"siliconflow-cn", "Pro/zai-org/GLM-5.1"},
		{"siliconflow-global", "zai-org/GLM-5.1"},
		{"minimax-cn", "minimax-m2.5"},
		{"minimax-cn", "minimax-m2.7"},
		{"minimax-global", "minimax-m2.5"},
		{"minimax-global", "minimax-m2.7"},
		{"mimo", "mimo-v2-pro"},
		{"mimo", "mimo-v2-omni"},
		{"mimo", "mimo-v2-flash"},
		{"openai", "gpt-5.3-codex"},
		{"openai", "gpt-5.2-codex"},
		{"openai", "gpt-5.2"},
		{"openai-oauth", "gpt-5.3-codex"},
		{"openai-oauth", "gpt-5.2-codex"},
		{"openai-oauth", "gpt-5.2"},
		{"openrouter", "moonshotai/kimi-k2.5"},
		{"moonshot-cn", "kimi-k2.5"},
		{"moonshot-global", "kimi-k2.5"},
		{"openrouter", "qwen/qwen3.5-35b-a3b"},
		{"openrouter", "qwen/qwen3.5-flash-02-23"},
		{"openrouter", "google/gemini-3-flash-preview"},
		{"gemini", "gemini-3-flash-preview"},
		{"openrouter", "google/gemini-3.5-flash"},
		// The native gemini provider is gone: Google exposes no per-key
		// remaining-balance endpoint at all (only RPM/TPM/RPD and tier), which
		// makes it unusable for a personal deployment that has to know what is
		// left. The google/* routes on OpenRouter stay — OpenRouter's own
		// balance is queryable, so the models remain reachable through a route
		// that can be monitored. Every model the provider ever served is listed
		// so a config pinned to one fails loudly instead of re-resolving.
		{"gemini", "gemini-3.5-flash"},
		{"gemini", "gemini-3.7-flash"},
		{"gemini", "gemini-3.5-flash-lite"},
		{"gemini", "gemini-3.1-flash-lite"},
		// The Anthropic vendor is gone entirely — the native provider and every
		// anthropic/* route on OpenRouter. Both generations are listed because
		// a config pinned to either must fail, not silently re-resolve.
		{"anthropic", "claude-opus-4-6"},
		{"anthropic", "claude-sonnet-4-6"},
		{"anthropic", "claude-opus-5"},
		{"anthropic", "claude-sonnet-5"},
		{"anthropic", "claude-haiku-4-5"},
		{"openrouter", "anthropic/claude-opus-4.6"},
		{"openrouter", "anthropic/claude-sonnet-4.6"},
		{"openrouter", "anthropic/claude-opus-5"},
		{"openrouter", "anthropic/claude-sonnet-5"},
		{"openrouter", "anthropic/claude-haiku-4.5"},
		// Dropped from their gateways' catalogs (2026-12): OpenRouter no longer
		// lists MiMo V2.5, and OpenCode Go replaced the Step 5 preview with the
		// released model.
		{"openrouter", "xiaomi/mimo-v2.5-pro"},
		{"openrouter", "xiaomi/mimo-v2.5"},
		{"opencode-go", "step-5-preview-free"},
		{"zhipu-cn", "glm-5.2"},
		{"zhipu-global", "glm-5.2"},
		{"openrouter", "z-ai/glm-5.2"},
		{"xai", "grok-4.20-0309-reasoning"},
		{"xai", "grok-4.20-0309-non-reasoning"},
		{"xai", "grok-4-1-fast-reasoning"},
		{"xai", "grok-4-1-fast-non-reasoning"},
		// The native mimo / minimax-cn / minimax-global providers are gone for
		// the same reason gemini is: neither exposes a remaining balance to an
		// inference key, and this deployment will not carry a provider it
		// cannot see the bottom of. The models stay reachable on OpenRouter as
		// xiaomi/mimo-* and minimax/minimax-m3, pinned to their own vendor's
		// upstream (see TestVendorPinnedOpenRouterRoutes).
		{"mimo", "mimo-v2.5-pro"},
		{"mimo", "mimo-v2.5"},
		{"minimax-cn", "minimax-m3"},
		{"minimax-global", "minimax-m3"},
		// xai goes with them, and it is the one removal that leaves NO route
		// behind: `x-ai/grok-4.6` exists on OpenRouter but was deliberately not
		// registered in its place. grok was never selected once in this
		// deployment's entire history, so adding a route would have been
		// adding, not simplifying. Re-registering it there is a one-line change
		// if that ever stops being true.
		{"xai", "grok-4.6"},
		// SiliconFlow goes for a third reason, not the balance one: its
		// /v1/user/info answers a Bearer key fine but reports 0 (2026-08-22)
		// or -47.52 (2026-06-27) against a real console balance of ~¥48 on a
		// credit-line account, so the number was never usable. The account is
		// refunded and closed out. Nothing is stranded — SiliconFlow served
		// open weights and was pinned to GLM-5.2, one generation behind the
		// glm-5.3 that zhipu-cn / zhipu-global / openrouter all serve today.
		{"siliconflow-cn", "Pro/zai-org/GLM-5.2"},
		{"siliconflow-global", "zai-org/GLM-5.2"},
		// DeepSeek retired V4-Flash and V4-Flash-Vision-Exp on 2026-09-10 and
		// folded both into one natively-multimodal deepseek-flash (V4.1-Flash).
		// They are listed here even though DeepSeek still ROUTES both names to
		// the new model: that routing is announced as temporary with no end
		// date, so a config left pointing at one is a deployment riding an
		// alias that can vanish without warning. Failing at config load is the
		// only moment that is visible. Every alias is enumerated because
		// ValidateProviderModelType keys on the full modelType string.
		{"deepseek", "deepseek-v4-flash"},
		{"deepseek", "deepseek-v4-flash-instant"},
		{"deepseek", "deepseek-v4-flash[high]"},
		{"deepseek", "deepseek-v4-flash[max]"},
		{"deepseek", "deepseek-v4-flash-vision-exp"},
		{"deepseek", "deepseek-v4-flash-vision-exp-instant"},
		{"deepseek", "deepseek-v4-flash-vision-exp[high]"},
		{"deepseek", "deepseek-v4-flash-vision-exp[max]"},
		// The OpenRouter route went with it. deepseek/deepseek-v4.1-flash
		// replaces it there and is cheaper for the same vendor weights
		// ($0.15/$0.60 against the retired route's $0.22/$0.66).
		{"openrouter", "deepseek/deepseek-v4-flash-vision-exp"},
		// 2026-12 sweep. Google deprecated gemini-3.7-flash and answers it on
		// its own API by routing to gemini-3.8-flash, which replaces it here;
		// gemini-3.1-flash-lite shuts down 2027-05-07 in favour of the
		// already-registered 3.5-flash-lite.
		{"openrouter", "google/gemini-3.7-flash"},
		{"openrouter", "google/gemini-3.1-flash-lite"},
		// Moonshot marked kimi-k2.6 deprecated, closed it to accounts
		// registered after 2026-11-01 and announced retirement for late
		// December; kimi-k3 stays on the native routes. kimi-k2.5 used to be
		// migrated to k2.6 and now fails here like any other retired id.
		{"moonshot-cn", "kimi-k2.6"},
		{"moonshot-global", "kimi-k2.6"},
		{"openrouter", "moonshotai/kimi-k2.6"},
		// Codex dropped gpt-5.6-sol/terra from its picker on 2026-12-02 and
		// moves remaining threads to gpt-6.2-sol / gpt-6.1-terra on 12-23.
		// Only the subscription route loses them: the API-key route has no
		// announced retirement and keeps both.
		{"openai-oauth", "gpt-5.6-sol"},
		{"openai-oauth", "gpt-5.6-sol[high]"},
		{"openai-oauth", "gpt-5.6-terra"},
		{"openai-oauth", "gpt-5.6-terra[high]"},
		// deepseek-v4-pro is superseded by the V4.1 generation.
		{"deepseek", "deepseek-v4-pro"},
		{"deepseek", "deepseek-v4-pro-instant"},
		{"deepseek", "deepseek-v4-pro[high]"},
		{"deepseek", "deepseek-v4-pro[max]"},
		{"opencode-go", "deepseek-v4-pro"},
		{"opencode-go", "deepseek-v4-pro[high]"},
		{"opencode-go", "deepseek-v4-pro[max]"},
	}

	for _, tc := range cases {
		t.Run(tc.provider+"/"+tc.model, func(t *testing.T) {
			if err := ValidateProviderModelType(tc.provider, tc.model); err == nil {
				t.Fatalf("ValidateProviderModelType(%q, %q) = nil, want error", tc.provider, tc.model)
			}
			if got := ContextWindowForModel(tc.provider, tc.model); got != 0 {
				t.Fatalf("ContextWindowForModel(%q, %q) = %d, want 0", tc.provider, tc.model, got)
			}
		})
	}
}

func TestOpenAIPriceBreakModelRegistration(t *testing.T) {
	cases := []struct {
		provider string
		model    string
	}{
		{"openai", "gpt-5.6-sol"},
		{"openai", "gpt-5.6-terra"},
		{"openai", "gpt-5.6-luna"},
		{"openai", "gpt-6-luna"},
		{"openai", "gpt-6.1-terra"},
		{"openai", "gpt-6.2-sol"},
		{"openai-oauth", "gpt-5.6-luna"},
		{"openai-oauth", "gpt-6.2-sol"},
		{"openai-oauth", "gpt-6.2-astra"},
		{"openai-oauth", "gpt-6.1-sol"},
		{"openai-oauth", "gpt-6.1-terra"},
		{"openai-oauth", "gpt-6-sol"},
		{"openai-oauth", "gpt-6-astra"},
		{"openai-oauth", "gpt-6-luna"},
	}

	for _, tc := range cases {
		t.Run(tc.provider+"/"+tc.model, func(t *testing.T) {
			if err := ValidateProviderModelType(tc.provider, tc.model); err != nil {
				t.Fatalf("ValidateProviderModelType(%q, %q) = %v, want nil", tc.provider, tc.model, err)
			}
			// Deliberately 272000, not the model's real capacity (372K on
			// gpt-5.6, 500K on gpt-6.1): past 272K input, OpenAI bills the
			// whole request at long-context rates. See longContextPriceBreak.
			if got := ContextWindowForModel(tc.provider, tc.model); got != longContextPriceBreak {
				t.Fatalf("ContextWindowForModel(%q, %q) = %d, want %d (the long-context price break, not the real capacity)",
					tc.provider, tc.model, got, longContextPriceBreak)
			}
			if !SupportsVision(tc.provider, tc.model) {
				t.Fatalf("SupportsVision(%q, %q) = false, want true", tc.provider, tc.model)
			}
		})
	}
}

// TestLongContextPriceBreakStaysUnderPriceBreak guards the invariant that actually
// matters: Tier 2 compression must fire before input can reach OpenAI's 272K
// higher-usage threshold. The registered window is the only input to that
// calculation, so a well-meaning "restore the real 372K capacity" edit would
// silently reintroduce double billing. This asserts the math, not the constant.
func TestLongContextPriceBreakStaysUnderPriceBreak(t *testing.T) {
	const priceBreak = 272000

	if longContextPriceBreak > priceBreak {
		t.Fatalf("longContextPriceBreak = %d exceeds the %d price break: every request past %d is billed 2x input / 1.5x output",
			longContextPriceBreak, priceBreak, priceBreak)
	}

	// Mirror thread.ComputeContextThresholds (Tier 2 fires at 50% of the
	// window) and thread.contextLoopBudget, the last-resort trim line that is
	// the actual hard bound on request size: min(92% of the window,
	// window − maxTokens − 10K) with the 16,384 maxTokens default. Tier 2
	// firing under the break is the soft guarantee; the trim line staying
	// under it is the structural one — a "restore the real 372K capacity"
	// edit would push the trim line to ~342K and reintroduce double billing
	// even though Tier 2 (at 186K) would still look safe.
	tier2At := longContextPriceBreak * 50 / 100
	if tier2At >= priceBreak {
		t.Fatalf("Tier 2 would not fire until %d tokens, at or past the %d price break", tier2At, priceBreak)
	}
	trimAt := min(longContextPriceBreak*92/100, longContextPriceBreak-16384-10000)
	if trimAt >= priceBreak {
		t.Fatalf("the context budget trim line %d is at or past the %d price break: requests in between are billed 2x", trimAt, priceBreak)
	}
	t.Logf("price-break window %d → Tier 2 at %d, trim line at %d, %d tokens of headroom under the %d price break",
		longContextPriceBreak, tier2At, trimAt, priceBreak-trimAt, priceBreak)
}

// TestGemini38FlashRegistration pins the route gemini-3.8-flash is
// reachable by. The openRouterModels assertion is the one that would otherwise
// fail silently: a model listed in the registration but missing from that map
// gets the zero-value meta, so it ships with no reasoning effort and no
// provider.order pin — a working request, routed to whichever upstream
// OpenRouter picks, with thinking off.
func TestGemini38FlashRegistration(t *testing.T) {
	cases := []struct {
		provider string
		model    string
	}{
		// OpenRouter only: the native gemini provider was removed (no
		// remaining-balance endpoint of any kind, see the retirement list).
		{"openrouter", "google/gemini-3.8-flash"},
	}

	for _, tc := range cases {
		t.Run(tc.provider+"/"+tc.model, func(t *testing.T) {
			if err := ValidateProviderModelType(tc.provider, tc.model); err != nil {
				t.Fatalf("ValidateProviderModelType(%q, %q) = %v, want nil", tc.provider, tc.model, err)
			}
			if got := ContextWindowForModel(tc.provider, tc.model); got != 1048576 {
				t.Fatalf("ContextWindowForModel(%q, %q) = %d, want 1048576", tc.provider, tc.model, got)
			}
			if !SupportsVision(tc.provider, tc.model) {
				t.Fatalf("SupportsVision(%q, %q) = false, want true", tc.provider, tc.model)
			}
			if !SupportsAudio(tc.provider, tc.model) {
				t.Fatalf("SupportsAudio(%q, %q) = false, want true", tc.provider, tc.model)
			}
		})
	}

	meta, ok := openRouterModels["google/gemini-3.8-flash"]
	if !ok {
		t.Fatal("google/gemini-3.8-flash missing from openRouterModels — it would ship with no thinking opts and no provider.order")
	}
	if len(meta.ThinkingOpts) == 0 {
		t.Error("google/gemini-3.8-flash has no ThinkingOpts, want reasoning effort set")
	}
	if len(meta.ProviderOrder) == 0 {
		t.Error("google/gemini-3.8-flash has no ProviderOrder, want the google-ai-studio pin")
	}

	// Adding a model must not displace the ones already registered.
	if err := ValidateProviderModelType("openrouter", "google/gemini-3.5-flash-lite"); err != nil {
		t.Errorf("ValidateProviderModelType(openrouter, google/gemini-3.5-flash-lite) = %v, want nil", err)
	}
}

// TestOpenRouterModelOptsHaveNoStaleEntries is retirement hygiene for the one
// map that is not reachable through the registration API. Removing a model
// from RegisterProvider is what the retirement test above checks; the
// per-model request options live in a separate literal, and a leftover entry
// there is invisible — it validates nothing, breaks nothing, and quietly
// documents a routing decision for a model that can no longer be selected.
func TestOpenRouterModelOptsHaveNoStaleEntries(t *testing.T) {
	registered := make(map[string]bool)
	for _, m := range SupportedModelsForProvider("openrouter") {
		registered[m] = true
	}
	for model := range openRouterModels {
		if !registered[model] {
			t.Errorf("openRouterModels has an entry for %q, which openrouter no longer registers — delete it", model)
		}
	}
}

// TestGemini35FlashLiteRegistration covers the second Gemini lite entry. The
// ThinkingOpts assertion is inverted on purpose: every other google entry in
// openRouterModels carries a reasoning effort, and 3.1-flash-lite deliberately
// does not — a lite model is chosen for price, and quietly enabling reasoning
// on it bills for tokens nobody asked for. 3.5-flash-lite follows its sibling,
// not the flash entry above it.
func TestGemini35FlashLiteRegistration(t *testing.T) {
	cases := []struct {
		provider string
		model    string
	}{
		{"openrouter", "google/gemini-3.5-flash-lite"},
	}

	for _, tc := range cases {
		t.Run(tc.provider+"/"+tc.model, func(t *testing.T) {
			if err := ValidateProviderModelType(tc.provider, tc.model); err != nil {
				t.Fatalf("ValidateProviderModelType(%q, %q) = %v, want nil", tc.provider, tc.model, err)
			}
			if got := ContextWindowForModel(tc.provider, tc.model); got != 1048576 {
				t.Fatalf("ContextWindowForModel(%q, %q) = %d, want 1048576", tc.provider, tc.model, got)
			}
			if !SupportsVision(tc.provider, tc.model) {
				t.Fatalf("SupportsVision(%q, %q) = false, want true", tc.provider, tc.model)
			}
			if !SupportsAudio(tc.provider, tc.model) {
				t.Fatalf("SupportsAudio(%q, %q) = false, want true", tc.provider, tc.model)
			}
		})
	}

	meta, ok := openRouterModels["google/gemini-3.5-flash-lite"]
	if !ok {
		t.Fatal("google/gemini-3.5-flash-lite missing from openRouterModels — it would ship with no provider.order pin")
	}
	if len(meta.ProviderOrder) == 0 {
		t.Error("google/gemini-3.5-flash-lite has no ProviderOrder, want the google-ai-studio pin")
	}
	if len(meta.ThinkingOpts) != 0 {
		t.Error("google/gemini-3.5-flash-lite has ThinkingOpts, want none — a lite model is priced for no reasoning, like 3.1-flash-lite")
	}
}

// TestFableModelsAreNeverRegistered enforces a standing project policy: nagobot
// does not support Anthropic's Fable line, on any provider, ever.
//
// Every Anthropic route was removed on cost grounds, so today this test has
// nothing to catch — which is exactly why it stays. The vendor ban is a pricing
// decision and could be revisited; the Fable ban is not, and it must survive
// that reversal. Should any Anthropic route ever come back, Fable does not come
// back with it.
//
// It is a sweep rather than a list of ids because the policy is about a FAMILY,
// not about the ids that happen to exist today. `anthropic/claude-fable-5` is
// still routable on OpenRouter and would otherwise be a one-line addition that
// nothing objects to; a future `claude-fable-6` has to be caught by the same
// test without anyone remembering it exists. Enumerating ids would fail exactly
// once — the first time someone adds the next one.
func TestFableModelsAreNeverRegistered(t *testing.T) {
	for _, providerName := range SupportedProviders() {
		for _, model := range SupportedModelsForProvider(providerName) {
			if strings.Contains(strings.ToLower(model), "fable") {
				t.Errorf("provider %q registers %q — Fable models are deliberately unsupported (see CLAUDE.md); remove it rather than relaxing this test",
					providerName, model)
			}
		}
	}

	// The ids that exist today, asserted through the validator the rest of the
	// system actually calls.
	for _, tc := range []struct{ provider, model string }{
		{"anthropic", "claude-fable-5"},
		{"openrouter", "anthropic/claude-fable-5"},
	} {
		if err := ValidateProviderModelType(tc.provider, tc.model); err == nil {
			t.Errorf("ValidateProviderModelType(%q, %q) = nil, want an error", tc.provider, tc.model)
		}
	}
}

// TestVendorPinnedOpenRouterRoutes guards the models whose ONLY route is now
// OpenRouter. For most entries an absent ProviderOrder is a missed
// optimization; for these it is a silent substitution of the product.
//
// OpenRouter serves xiaomi/mimo-v2.5-pro from 7 upstreams, minimax/minimax-m3
// from 13 and deepseek/deepseek-v4.1-flash from 3 (DeepSeek and Novita both
// reporting an unknown quantization, DeepInfra at fp8), at quantizations
// ranging from bf16 down to fp4. Unpinned, two identical requests can be
// answered by two different sets of weights, and nothing in the response says
// so. The native providers used to make this moot by reaching the vendor
// directly; with them deleted, the pin is the only thing that still does.
func TestVendorPinnedOpenRouterRoutes(t *testing.T) {
	want := map[string]string{
		"xiaomi/mimo-v2.6-pro":         "xiaomi",
		"xiaomi/mimo-v2.6-flash":       "xiaomi",
		"minimax/minimax-m3":           "minimax",
		"minimax/minimax-m4":           "minimax",
		"minimax/minimax-m3.1-flash":   "minimax",
		"z-ai/glm-5.4":                 "z-ai",
		"moonshotai/kimi-k3.1-pro":     "moonshotai",
		"moonshotai/kimi-k3.2-flash":   "moonshotai",
		"deepseek/deepseek-v4.1-flash": "deepseek",
	}
	registered := make(map[string]bool)
	for _, m := range SupportedModelsForProvider("openrouter") {
		registered[m] = true
	}
	for model, upstream := range want {
		if !registered[model] {
			t.Errorf("%s is no longer registered on openrouter — it is the only route left to that model", model)
			continue
		}
		meta, ok := openRouterModels[model]
		if !ok {
			t.Errorf("%s has no openRouterModels entry: it ships with the zero-value meta, so no upstream pin and no thinking opts", model)
			continue
		}
		if len(meta.ProviderOrder) == 0 || meta.ProviderOrder[0] != upstream {
			t.Errorf("%s ProviderOrder = %v, want first entry %q — unpinned, OpenRouter may answer from a differently quantized host",
				model, meta.ProviderOrder, upstream)
		}
	}
}
