package alert

import "github.com/HoskeOwl/ductdash/internal/i18n"

// causes lists the failure causes from package probe and from incidents. The database stores them in English,
// so old incidents are shown in the site language too. Longer strings come before similar shorter ones.
var causes = []string{
	i18n.K("timeout"),
	i18n.K("check canceled"),
	i18n.K("connection refused"),
	i18n.K("connection closed unexpectedly"),
	i18n.K("host unreachable"),
	i18n.K("name not found in DNS"),
	i18n.K("too many redirects"),
	i18n.K("invalid address"),
	i18n.K("TLS error: the certificate was issued for a different name"),
	i18n.K("TLS error: the certificate is signed by an unknown authority"),
	i18n.K("TLS error: the certificate has expired"),
	i18n.K("TLS error: the certificate is invalid"),
	i18n.K("TLS error: the certificate failed verification"),
	i18n.K("TLS error: the server did not respond over TLS"),
	i18n.K("cannot connect to the server"),
	i18n.K("the service reports {status}"),
	i18n.K("the response does not contain “{text}”"),
	i18n.K("code {code} is not a success code"),
	i18n.K("code {code}"),
	i18n.K("call failed: {code}"),
	i18n.K("connection error: {error}"),
	i18n.K("Response time {n} ms"),
	i18n.K("Response time {n} s"),
}

// CauseText translates a failure cause. The system error text inside it stays in English.
func CauseText(l *i18n.Locale, s string) string { return l.Match(s, causes) }
