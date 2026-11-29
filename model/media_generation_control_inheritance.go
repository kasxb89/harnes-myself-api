package model

// Old dashboards know the original execution fields but may omit newer private
// controls. Explicit policy names and a non-nil empty map remain real edits.
func InheritMissingMediaExecutionControls(def *ModelConfiguration, previous ModelConfiguration) {
	if def == nil || def.Kind != previous.Kind || def.MediaExecution == nil || previous.MediaExecution == nil {
		return
	}
	next, old := def.MediaExecution, previous.MediaExecution
	if next.ParameterPolicy == "" {
		next.ParameterPolicy = old.ParameterPolicy
	}
	if next.GoNativeParameters == nil {
		next.GoNativeParameters = old.GoNativeParameters
	}
	if next.LanePolicy == "" {
		next.LanePolicy = old.LanePolicy
	}
	if next.LegacyPolicy == "" {
		next.LegacyPolicy = old.LegacyPolicy
	}
}
