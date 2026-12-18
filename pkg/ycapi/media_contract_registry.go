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
