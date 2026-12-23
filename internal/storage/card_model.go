package storage

// CardModel names the model that words the main card under cfg, leaving the
// personal insight lab aside. It asks conclusionAuthor, the function live
// generation uses, so the Admin UI cannot drift from it.
func CardModel(cfg AIConfig) (provider, model, reasoningEffort string, err error) {
	cfg.lab, cfg.labSlot = nil, ""
	_, resolved, err := conclusionAuthor(cfg)
	if err != nil {
		return "", "", "", err
	}
	return cfg.Provider, resolved.Model, resolved.ReasoningEffort, nil
}
