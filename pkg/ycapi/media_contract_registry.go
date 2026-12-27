package ycapi

import (
	"crypto/sha256"
	_ "embed"
	"fmt"

	"github.com/QuantumNous/new-api/common"
)

// This is the exact released protocol source required for a rolling parameter
// migration, not a database/configuration backup. Publication never removes
// the historical protocol or rewrites an original operation's receipt.
//
//go:embed media-contracts-df73-compat.json
var previousMediaContractData []byte

// Only the three replaced 1218 contracts are needed in addition to the
// unchanged current digests and the original df73 factory source.
//
//go:embed media-contracts-1218-compat.json
var previous1218MediaContractData []byte

// These six exact b7 contracts retain original operation recovery across the
// next refresh; the other 69 b7 contract digests remain current.
//
//go:embed media-contracts-b7-compat.json
var previousB7MediaContractData []byte

// These eight released63 contracts retain their exact interpretation and
// original operation recovery after the next source-only parameter refresh.
//
//go:embed media-contracts-63-compat.json
var previous63MediaContractData []byte

// Only these five replaced 61cb image contracts require another exact source
// slice. Their original parameters and operation recovery remain independent
// of the current supplier declaration.
//
//go:embed media-contracts-61cb-compat.json
var previous61cbMediaContractData []byte

var registeredMediaContracts map[string]map[string]MediaContract

func init() {
	if mediaContractError != nil {
		return
	}
	if fmt.Sprintf("%x", sha256.Sum256(previousMediaContractData)) != "633bac909b42c049a52a1802caba1d6736812fc8d16dda1c10f575ab7941de47" {
		panic("invalid previous YCAPI protocol source")
	}
	var previous mediaContractSnapshot
	if common.Unmarshal(previousMediaContractData, &previous) != nil || previous.SchemaVersion != 1 || previous.SourceSHA256 != "2fd32201ab072ec6f9dd6b5d599a1b82bce03bdb354243f6e4681c1de2a0421a" || len(previous.Sources) != 8 || len(previous.Models) != 75 {
		panic("invalid previous YCAPI protocol snapshot")
	}
	registeredMediaContracts = map[string]map[string]MediaContract{}
	for _, current := range mediaContracts.Models {
		registeredMediaContracts[current.ID] = map[string]MediaContract{MediaContractSHA256(current): current}
	}
	if fmt.Sprintf("%x", sha256.Sum256(previous61cbMediaContractData)) != "bf3cf3ccab512b96e3a2878503f8b78f6aed52d2e11c1d8c2c7abf357eaab5db" {
		panic("invalid released61cb YCAPI protocol source")
	}
	var previous61cb mediaContractSnapshot
	if common.Unmarshal(previous61cbMediaContractData, &previous61cb) != nil || previous61cb.SchemaVersion != 1 || previous61cb.CheckedAt != "2026-12-25T03:34:54.842416+00:00" || previous61cb.SourceSHA256 != "70b469bd4099dedcb438c0c3c0339ef634488f4ae7413e5b4819f96621691b09" || len(previous61cb.Sources) != 14 || len(previous61cb.Models) != 5 {
		panic("invalid released61cb YCAPI protocol snapshot")
	}
	expected61cb := map[string]string{
		"ycapi-gpt-image-2.6-flare":          "98fe7f8b337d6219bda868325336044b9aec709a272eed37cc6cc869ce9bd452",
		"ycapi-gpt-image-2":                  "9a3a0a1e9e2d132a41ecd796fb692111736b4c0bc5c2f156440b24308be4a418",
		"ycapi-mj_imagine":                   "126defe93d450d310abbfe146820d94eb271b12d0df8c038ac7cc97c60f91fb1",
		"ycapi-gemini-nano-banana-2.1-image": "cce18f40e51a020b6ad192f592ce0806872485d5a1bc5d06ce6a6a0036a67efc",
		"ycapi-gemini-3.1-flash-lite-image":  "f3ffa8b6e42c87b217a164c5738db9f3047ca0df37ed82d12b21c452eb9fa2df",
	}
	for _, old := range previous61cb.Models {
		current, known := LookupMediaContract(old.ID)
		digest := MediaContractSHA256(old)
		if !known || expected61cb[old.ID] != digest || old.NativeID != current.NativeID || old.Kind != current.Kind || old.UpstreamPublicID != current.UpstreamPublicID || old.Available != current.Available {
			panic("released61cb YCAPI protocol identity changed")
		}
		delete(expected61cb, old.ID)
		registeredMediaContracts[old.ID][digest] = old
	}
	if len(expected61cb) != 0 {
		panic("released61cb YCAPI protocol identities are missing")
	}
	if fmt.Sprintf("%x", sha256.Sum256(previous63MediaContractData)) != "66e75fd75d101a364737ec769930d23f0b96c0b77e9f6512550d5a9b856a2809" {
		panic("invalid released63 YCAPI protocol source")
	}
	var previous63 mediaContractSnapshot
	if common.Unmarshal(previous63MediaContractData, &previous63) != nil || previous63.SchemaVersion != 1 || previous63.CheckedAt != "2026-12-20T07:27:53.214488+00:00" || previous63.SourceSHA256 != "44c185cc8ea4aea0bc5b001b6e061e566143e4fb40e0acc24f265b4dd8836454" || len(previous63.Sources) != 0 || len(previous63.Models) != 8 {
		panic("invalid released63 YCAPI protocol snapshot")
	}
	expected63 := map[string]bool{
		"ycapi-seedance-2-5-special":      true,
		"ycapi-seedance-2-0-special":      true,
		"ycapi-magi-2-special":            true,
		"ycapi-muse-video":                true,
		"ycapi-kling-v4":                  true,
		"ycapi-minimax-h3":                true,
		"ycapi-veo-4-omni":                true,
		"ycapi-seedance-2-0-ecom-special": true,
	}
	for _, old := range previous63.Models {
		current, known := LookupMediaContract(old.ID)
		if !known || !expected63[old.ID] || old.NativeID != current.NativeID || old.Kind != current.Kind || old.UpstreamPublicID != current.UpstreamPublicID || old.Available != current.Available {
			panic("released63 YCAPI protocol identity changed")
		}
		delete(expected63, old.ID)
		registeredMediaContracts[old.ID][MediaContractSHA256(old)] = old
	}
	if len(expected63) != 0 {
		panic("released63 YCAPI protocol identities are missing")
	}
	if fmt.Sprintf("%x", sha256.Sum256(previousB7MediaContractData)) != "6c26cba3e14aa68e39537af99ad08c66e24b2ad3dde9d5883d63c12fce5ee447" {
		panic("invalid b7 YCAPI protocol source")
	}
	var previousB7 mediaContractSnapshot
	if common.Unmarshal(previousB7MediaContractData, &previousB7) != nil || previousB7.SchemaVersion != 1 || previousB7.CheckedAt != "2026-12-19T06:44:36.805113+00:00" || previousB7.SourceSHA256 != "71256becf1ea327d76cb4325f0059b6b3769afba661da935d82804aba2253813" || len(previousB7.Sources) != 0 || len(previousB7.Models) != 6 {
		panic("invalid b7 YCAPI protocol snapshot")
	}
	expectedB7 := map[string]string{
		"ycapi-gpt-image-2.6-sunburst": "76cb7e5a86ffbeed91f72a5799836c88120af24ae3b543c303e0a9a35afcc129",
		"ycapi-gpt-image-2.6-flare":    "f8336e3a88313a5a616885b5f2a753b35ccce1cd4fc6fa4266e1d218523d0476",
		"ycapi-seedance-2-0-special":   "53b9305b4fefde83a528a4395dac8470f1a6d7df0e28294b8d9eb37a5b82b16b",
		"ycapi-muse-video":             "5dd1e28bfe20440dc4704fde2fecffabe6108e9d8c5ec6d27851723c28255ddd",
		"ycapi-grok-imagine-video":     "93a672043cfef5f8294c9103fa0c099f0f1a8626eab2e4c2c57be0a4722d4c29",
		"ycapi-omni-flash-1-2":         "157d8fc4d13382c12370204a630944570be3c0925283c08168936a87f3908bff",
	}
	for _, old := range previousB7.Models {
		current, known := LookupMediaContract(old.ID)
		digest := MediaContractSHA256(old)
		if !known || expectedB7[old.ID] != digest || old.NativeID != current.NativeID || old.Kind != current.Kind || old.UpstreamPublicID != current.UpstreamPublicID {
			panic("b7 YCAPI protocol identity changed")
		}
		delete(expectedB7, old.ID)
		// b7 already used the refreshed interpretation rules. Do not apply the
		// original df73 interpretation to these released parameter revisions.
		registeredMediaContracts[old.ID][digest] = old
	}
	if len(expectedB7) != 0 {
		panic("b7 YCAPI protocol identities are missing")
	}
	if fmt.Sprintf("%x", sha256.Sum256(previous1218MediaContractData)) != "cbfe796a6031d613ee4060f9d98dd3360bf84fa557a3b2e46476b53527d21daa" {
		panic("invalid 1218 YCAPI protocol source")
	}
	var previous1218 mediaContractSnapshot
	if common.Unmarshal(previous1218MediaContractData, &previous1218) != nil || previous1218.SchemaVersion != 1 || previous1218.CheckedAt != "2026-12-18T03:13:49.446217+00:00" || previous1218.SourceSHA256 != "af0ca534302a9a12ad541562f3080407382ac7bdaa374af437c2263f38f852c2" || len(previous1218.Sources) != 0 || len(previous1218.Models) != 3 {
		panic("invalid 1218 YCAPI protocol snapshot")
	}
	expected1218 := map[string]string{
		"ycapi-grok-imagine-video":        "58df86684c3cff4ae35ac52d8ee39f51e7fcf0ca6373febf9c7e42fd070cac2a",
		"ycapi-veo-4-omni":                "5c27cae009038eae739f8d1b6cf40093fefce079bc4b3469af391dfce7a84c40",
		"ycapi-seedance-2-0-ecom-special": "b212dca7f5cac79e558f7b9c3acca7acaa293a10dfe7c2a75b2eefc9eedfdf2f",
	}
	for _, old := range previous1218.Models {
		current, known := LookupMediaContract(old.ID)
		digest := MediaContractSHA256(old)
		if !known || expected1218[old.ID] != digest || old.NativeID != current.NativeID || old.Kind != current.Kind || old.UpstreamPublicID != current.UpstreamPublicID {
			panic("1218 YCAPI protocol identity changed")
		}
		delete(expected1218, old.ID)
		// This revision already used the refreshed interpretation rules.
		registeredMediaContracts[old.ID][digest] = old
	}
	if len(expected1218) != 0 {
		panic("1218 YCAPI protocol identities are missing")
	}
	seen := map[string]bool{}
	for _, old := range previous.Models {
		current, known := LookupMediaContract(old.ID)
		if !known || seen[old.ID] || old.ID != current.ID || old.NativeID != current.NativeID || old.Kind != current.Kind || old.UpstreamPublicID != current.UpstreamPublicID {
			panic("previous YCAPI protocol identity changed")
		}
		seen[old.ID] = true
		digest := MediaContractSHA256(old)
		if _, same := registeredMediaContracts[old.ID][digest]; !same {
			old.previousRules = true
			registeredMediaContracts[old.ID][digest] = old
		}
	}
}

// MediaContractSHA256 is the existing full canonical contract digest. Private
// interpretation-profile state is not serialized into public/supplier JSON.
func MediaContractSHA256(contract MediaContract) string {
	raw, err := common.Marshal(contract)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

// ResolveMediaContract accepts only the public canonical model ID and an exact
// registered full digest. Empty/unknown/cross-model digests have no fallback.
func ResolveMediaContract(id, digest string) (MediaContract, bool) {
	byHash, known := registeredMediaContracts[id]
	if !known || len(digest) != 64 {
		return MediaContract{}, false
	}
	contract, known := byHash[digest]
	if !known {
		return MediaContract{}, false
	}
	raw, err := common.Marshal(contract)
	if err != nil {
		return MediaContract{}, false
	}
	var detached MediaContract
	if common.Unmarshal(raw, &detached) != nil {
		return MediaContract{}, false
	}
	detached.previousRules = contract.previousRules
	return detached, true
}

// PreviousMediaContracts exposes the exact released factory metadata while
// explicit current-source review continues to use MediaContracts().
func PreviousMediaContracts() ([]MediaContract, error) {
	var previous mediaContractSnapshot
	if err := common.Unmarshal(previousMediaContractData, &previous); err != nil {
		return nil, err
	}
	for i, contract := range previous.Models {
		resolved, ok := ResolveMediaContract(contract.ID, MediaContractSHA256(contract))
		if !ok {
			return nil, fmt.Errorf("previous YCAPI protocol is not registered: %s", contract.ID)
		}
		previous.Models[i] = resolved
	}
	return previous.Models, nil
}

// RegisteredMediaContracts supplies the bounded known material-role history for
// receipt redaction. It does not select or authorize a new execution revision.
func RegisteredMediaContracts(id string) []MediaContract {
	contracts := []MediaContract{}
	current, known := LookupMediaContract(id)
	if !known || id != current.ID {
		return contracts
	}
	currentSHA := MediaContractSHA256(current)
	if resolved, ok := ResolveMediaContract(id, currentSHA); ok {
		contracts = append(contracts, resolved)
	}
	for digest := range registeredMediaContracts[id] {
		if digest != currentSHA {
			resolved, _ := ResolveMediaContract(id, digest)
			contracts = append(contracts, resolved)
		}
	}
	return contracts
}
