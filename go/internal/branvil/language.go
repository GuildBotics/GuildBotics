package branvil

import "guildbotics/go/internal/base"

const languageFile = "owner-language"

type ownerLanguage struct {
	Language string `json:"language"`
}

func (l Layout) ownerLanguage() (ownerLanguage, error) {
	data, found, err := base.ReadIfPresent(l.path(languageFile))
	if err != nil || !found {
		return ownerLanguage{}, err
	}
	return checkedLanguage(string(data))
}

func checkedLanguage(language string) (ownerLanguage, error) {
	if language != "en" && language != "ja" {
		return ownerLanguage{}, errInvalid("%s", base.T("en", "integrations.branvil.api.invalid_language"))
	}
	return ownerLanguage{language}, nil
}

func (a *App) setOwnerLanguage(r *request) (ownerLanguage, error) {
	if err := r.caller.requireOwner(); err != nil {
		return ownerLanguage{}, err
	}
	input, err := decode[struct {
		Language   string `json:"language"`
		Initialize bool   `json:"initialize"`
	}](r)
	if err != nil {
		return ownerLanguage{}, err
	}
	value, err := checkedLanguage(input.Language)
	if err != nil {
		return ownerLanguage{}, err
	}
	a.languageMu.Lock()
	defer a.languageMu.Unlock()
	if input.Initialize {
		current, err := a.Layout.ownerLanguage()
		if err != nil || current.Language != "" {
			return current, err
		}
	}
	return value, base.AtomicWrite(a.Layout.path(languageFile), []byte(value.Language))
}
