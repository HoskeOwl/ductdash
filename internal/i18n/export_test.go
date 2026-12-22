package i18n

// Forms возвращает перевод ключа: формы числа или одну строку под пустым именем.
func (l *Locale) Forms(key string) map[string]string {
	t := l.Messages[key]
	if t.forms != nil {
		return t.forms
	}
	return map[string]string{"": t.one}
}

// PluralForms — формы, которые нужны языку, и сколько чисел до тысячи пишется в каждой.
func (l *Locale) PluralForms() map[string]int {
	out := map[string]int{}
	for n := range 1000 {
		out[pluralForm(l.tag, n)]++
	}
	return out
}
