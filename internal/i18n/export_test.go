package i18n

// Forms returns the translation of a key: plural forms or a single string under an empty name.
func (l *Locale) Forms(key string) map[string]string {
	t := l.Messages[key]
	if t.forms != nil {
		return t.forms
	}
	return map[string]string{"": t.one}
}

// PluralForms are the forms a language needs and how many numbers up to a thousand use each of them.
func (l *Locale) PluralForms() map[string]int {
	out := map[string]int{}
	for n := range 1000 {
		out[pluralForm(l.tag, n)]++
	}
	return out
}
