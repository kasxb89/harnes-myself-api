# Private supplier liability policies

`ModelConfiguration.supplier_liability_policy` is optional, private, prospective admission evidence. It compares the customer's ordinary frozen tariff with nominal supplier liability before funding. It does not set a price, rewrite settlement, expose procurement on public APIs, or turn reporting `CostRules` into purchasing authority.

This is an opt-in contract. A model with no policy keeps its existing behavior; adding the implementation does **not** govern or qualify every model in the combined 143-model catalog. Installation and review of each policy are separate normal configuration actions.

## Funding boundary

For an opted-in paid request, initial pricing, selected-group changes, fallback pricing, and effective image-count updates defer reservation. After final request conversion and overrides, the existing configuration read lock rechecks the captured model version and selected route. The cost/domain checks then precede the first `PreConsumeBilling` or an increased `Reserve`. The lock is released before provider IO.

Task plugins expose an owned copy of their already validated, cached submit descriptor. This evidence read invokes no plugin hook or network request. The task guard runs before the task's original first reservation. Its later HTTP check requires that earlier proof and original billing session; it cannot create a first task reservation late.

The requirement and provider-attempt flags survive channel/model retries. Selecting a nil policy later cannot discard an earlier requirement. Once a provider attempt has occurred, the policy does not authorise another application-level attempt. Rejection grants no automatic retry, regeneration, or generic “not accepted / no charge” proof. This is distinct from the native free-quote-only 422 contract.

Accepted originals retain their task/operation IDs, receipts, frozen expressions, usage snapshots, and funding identities. Retrieval and receipt-first replay do not become new submissions. Failure/refund handling stays on the existing paths. Zero/free cases are not strict-sale evidence; unsupported new offers may be refused, but the guard never turns their zero charge into a positive fee.

## What a reviewer must bind

Schema 1 uses `policy: reviewed_domains`, an evidence digest, a finite validity interval, and frozen `cny_per_usd` / `quota_per_usd`. Review the actual supplier unit and complete request domain, rather than a similarly named model or a dated average price.

Each domain names exactly one route and the existing retail-expression hash. The route binds the selected channel/configuration, credential digest, upstream model, protocol, POST origin/path, and any task plugin key, version, and **full compiled source** hash. The actual body model must agree: nested task `model_id`, modality, operation and lane remain price coordinates. Scalar parameters and usage constraints must match without silently dropping references or extra price controls.

`headers_exact` holds reviewed, nonsecret metadata only. All nonstandard account or price headers must match explicitly, including organisation/project and beta/fast-mode controls. Duplicate names/values, missing declared headers and unreviewed headers are rejected. Authentication is checked separately against the executing credential; plaintext keys, tokens and cookies do not belong in policy metadata.

Amounts are bounded plain decimal strings, without exponent notation. A fixed domain's `maximum_amount` is a **whole-operation** liability: do not multiply it again by image count, duration or output count. `CNY` is direct nominal CNY; `USD` uses the frozen conversion; `CREDIT` additionally requires an evidenced `per_usd`. Cash top-up discounts, gift lots and realised cash profit are separate concerns. Unknown cost is unavailable, not zero.

The already rounded, effective after-group quota must strictly exceed liability in the same currency. Equality fails. Effective group overrides, FX and quota units are rechecked; a displayed base price is insufficient. The customer charge continues to come from the same ordinary expression, with no private completion-time surcharge.

## Current proof domains

* `token_affine` uses reviewed maximum input/output/cache rates over a bounded domain. It declares cache inclusion semantics, supported cache modes/TTL, units per million and an aggregate token bound. The expression proof accounts for rounding and all admitted usage; a quote-time estimate alone is insufficient. Generative output limits and managed route capacity must be bounded. Ordinary supported text/function and embedding bodies are checked; unknown priced modalities/tools or request controls are not assumed harmless.
* `image_fixed` and `task_fixed` require a whole-order maximum and settlement-invariant retail. `retail_invariant` accepts the restricted constant tariff proof, without token, request, time or mutable usage dependencies.
* `retained_exact` is narrower than an administrator assertion. The host verifies the executing plugin against its current assembled builtin source and the reviewed YC legacy image/video branch whose completion hook leaves usage unchanged. Every expression usage key must match the exact frozen facts. In the current reviewed closure, assembled YC 1.0.6 has SHA256 `1134caaf9fdc732183d39dcb37a931f47a37cace8c664ad301828a1ef1296fcf`; retained 1.0.5 source `9adb6aa272a7ef595b8e985775d9c3971a94ceb4528b0d05a13be6e615271031` differs and cannot satisfy that proof. A semver label alone is never enough.

The current generic proof does not cover YC's proprietary chat envelope, multipart/file placeholders or reference arrays. H3's mutable duration/reference facts and TTS's measured input/output tokens cannot borrow a fixed-order invariant without a separate valid proof. UTF-8 byte counts and an estimated 8192 speech-output tokens are not supplier ceilings. Unsupported **domains** fail for an installed policy; this is not a blanket model-delisting operation or a claim that old nil-policy traffic is now qualified.

## Lifecycle and privacy

Older administrator forms that omit an existing policy inherit it. Removal requires the explicit schema-1 `disabled` sentinel with all other fields empty. A genuinely absent or disabled policy on a fresh request retains old behavior; sticky in-flight requirements still cannot be shed. A model cannot simultaneously select this policy and an active reviewed `TextCostPolicy`.

Keep evidence, credential digests, request bodies, supplier amounts and admission snapshots private. Public model/pricing/task responses do not gain cost fields. Normal configuration saves bind policy routes and retail hashes to the published definition; source tests do not install a policy or certify a live account.

## Bounded Boss embedding evidence

For future review of dedicated Boss channels 50/51, the retained official evidence is relevant only to a route that actually matches **Alibaba Cloud Model Studio `text-embedding-v4`**, synchronous JSON at `https://dashscope.aliyuncs.com/compatible-mode/v1/embeddings`. It does not establish either channel's current mapping, credential, configuration or retail margin.

The evidence records CNY **0.0005 per 1000 input tokens**, equivalently **0.5 per million**; at most **10 text inputs**, each at most **8192 tokens**. The aggregate **81920** bound is derived as 10 × 8192, not a separately advertised vendor field. Supported dimensions are 2048, 1536, 1024, 768, 512, 256, 128 and 64. This domain has no generated output-token budget, cache, function calls or web search. International endpoints, OpenSearch tariffs, async/BatchFile discounts, multimodal input and unreviewed cost controls are outside it. Free quota is not evidence of zero liability.

Evidence: `EMBEDDING-NOMINAL-AND-CAPACITY-EVIDENCE-R01.json`, retained with the release review. Primary documentation: [OpenAI-compatible embeddings](https://help.aliyun.com/zh/model-studio/embedding-interfaces-compatible-with-openai) and [text-embedding-v4](https://help.aliyun.com/zh/model-studio/text-embedding-v4). A future policy still needs current exact account/route/capacity and retail bindings; these documentation facts are not an applied configuration or profit PASS.

The authoritative types and validators are in [supplier_liability_policy.go](../pkg/billingexpr/supplier_liability_policy.go); admission implementations are [supplier_media_liability.go](../service/supplier_media_liability.go) and [supplier_text_liability.go](../service/supplier_text_liability.go).
