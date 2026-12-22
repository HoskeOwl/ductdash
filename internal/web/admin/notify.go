package admin

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/i18n"
	"github.com/HoskeOwl/ductdash/internal/notify"
	"github.com/HoskeOwl/ductdash/internal/store"
)

const (
	pageNotify      = "admin/notify"
	pageChannelForm = "admin/channel_form"
	pageChats       = "admin/chats"
	// testTimeout is how long to wait for the channel when sending a test.
	testTimeout = 20 * time.Second
)

// NotifyView is the "Notifications" page: channels, the group form and the list of groups.
type NotifyView struct {
	Notice   *Notice
	Channels []ChannelRow
	Groups   []GroupRow
	Group    *GroupFormView // nil means there are no groups yet
}

// ChannelRow is a channel in the list. The address is shown without the token.
type ChannelRow struct {
	ID      int64
	Name    string
	Address string
	Failing bool
	State   string // "Delivering", "1 queued"
}

// GroupRow is a group in the list.
type GroupRow struct {
	ID      int64
	Name    string
	Summary string // "10 probes, silent at night"
	Active  bool
}

// GroupFormView is the group form.
type GroupFormView struct {
	ID       int64
	Title    string
	Form     *Form
	Channels []GroupChoice
	Events   []GroupChoice
	Probes   []GroupChoice
	InGroup  int // how many probes are checked
}

var eventLabels = []struct{ value, text string }{
	{"down", i18n.K("Service went down")}, {"up", i18n.K("Service recovered")}, {"degraded", i18n.K("Responding slowly")},
	{"cert", i18n.K("Certificate expiring")}, {"domain", i18n.K("Domain expiring")},
}

// serviceName is the channel service taken from the address scheme: Telegram, Discord.
func (h *Handler) serviceName(c config.Channel) string {
	raw := h.resolve(c.URL)
	s := scheme(raw)
	if s == "" {
		s = strings.ToLower(c.Type)
	}
	if s == "" {
		return c.Name
	}
	return upperFirst(s)
}

// noSilent reports that the channel service has no messages without sound. For such a channel the form
// selects the digest for quiet hours.
func (h *Handler) noSilent(c config.Channel) bool {
	return h.serviceName(c) == upperFirst(config.ServiceSlack)
}

// resolve substitutes the environment variable for env:NAME and brings a copied webhook address
// to the shoutrrr form. The result contains a token.
func (h *Handler) resolve(raw string) string {
	if name, ok := strings.CutPrefix(raw, "env:"); ok {
		raw = strings.TrimSpace(h.Getenv(name))
	}
	return config.ChannelURL(raw)
}

func (h *Handler) notifyView(r *http.Request, g *GroupFormView) (NotifyView, error) {
	s, l := h.Config.Get(), h.loc()
	_, failed, err := h.Store.OpenAlerts(r.Context())
	if err != nil {
		return NotifyView{}, err
	}
	v := NotifyView{Group: g}
	for _, c := range s.Channels {
		row := ChannelRow{ID: c.ID, Name: c.Name, Address: config.DisplayURL(c.URL), State: l.T("Delivering")}
		if i := slices.IndexFunc(failed, func(a store.ChannelAlert) bool { return a.ID == c.ID }); i >= 0 {
			row.Failing, row.State = true, l.T("Not delivering")
			if n := failed[i].Queued; n > 0 {
				row.State = l.N("{n} queued", "{n} queued", n)
			}
		}
		v.Channels = append(v.Channels, row)
	}
	for _, x := range s.Groups {
		v.Groups = append(v.Groups, GroupRow{ID: x.ID, Name: x.Name, Summary: groupSummary(l, s, x), Active: g != nil && g.ID == x.ID})
	}
	return v, nil
}

func groupSummary(l *i18n.Locale, s *config.Snapshot, g config.Group) string {
	n := 0
	for _, p := range s.Probes {
		if slices.Contains(p.Notify, g.Name) {
			n++
		}
	}
	night := g.QuietFrom > g.QuietTo // across midnight; HH:MM values are compared as strings
	var mode string
	switch {
	case g.QuietFrom == "":
		mode = l.T("always with sound")
	case g.QuietMode == "defer" && night:
		mode = l.T("digest at night")
	case g.QuietMode == "defer":
		mode = l.T("digest during quiet hours")
	case night:
		mode = l.T("silent at night")
	default:
		mode = l.T("silent during quiet hours")
	}
	return l.List([]string{l.N("{n} probe", "{n} probes", n), mode})
}

func (h *Handler) renderNotify(w http.ResponseWriter, r *http.Request, status int, g *GroupFormView, n *Notice) {
	v, err := h.notifyView(r, g)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	v.Notice = n
	if status == http.StatusUnprocessableEntity {
		h.invalid(w, r, pageNotify, "admin/notify", v)
		return
	}
	h.Render.Render(w, r, status, pageNotify, "admin/notify", v)
}

// firstGroup is the form of the first group: it is open when no group is selected.
func (h *Handler) firstGroup() *GroupFormView {
	s := h.Config.Get()
	if len(s.Groups) == 0 {
		return nil
	}
	return h.groupFormView(s.Groups[0].ID, h.groupValues(s, s.Groups[0]))
}

func (h *Handler) notifyPage(w http.ResponseWriter, r *http.Request) {
	h.renderNotify(w, r, http.StatusOK, h.firstGroup(), nil)
}

func (h *Handler) groupValues(s *config.Snapshot, g config.Group) *Form {
	f := newForm("name", g.Name, "quiet_from", g.QuietFrom, "quiet_to", g.QuietTo, "quiet_mode", g.QuietMode)
	if g.QuietMode == "" {
		f.Values.Set("quiet_mode", "silent")
		if slices.ContainsFunc(s.Channels, func(c config.Channel) bool { return slices.Contains(g.Channels, c.Name) && h.noSilent(c) }) {
			f.Values.Set("quiet_mode", "defer")
		}
	}
	if g.RemindEvery > 0 {
		f.Values.Set("remind", decimal(float64(g.RemindEvery)/60))
	}
	f.Values["event"] = slices.Clone(g.Events)
	for _, c := range s.Channels {
		if slices.Contains(g.Channels, c.Name) {
			f.Values.Add("channel", strconv.FormatInt(c.ID, 10))
		}
	}
	for _, p := range s.Probes {
		if slices.Contains(p.Notify, g.Name) {
			f.Values.Add("probe", strconv.FormatInt(p.ID, 10))
		}
	}
	return f
}

func (h *Handler) groupFormView(id int64, f *Form) *GroupFormView {
	s := h.Config.Get()
	l := h.loc()
	v := &GroupFormView{ID: id, Title: l.T("New group"), Form: f}
	if i := byID(s.Groups, id, groupIDOf); i >= 0 {
		v.Title = l.T("Group “{name}”", "name", s.Groups[i].Name)
	}
	for _, c := range s.Channels {
		cid := strconv.FormatInt(c.ID, 10)
		v.Channels = append(v.Channels, GroupChoice{Value: cid, Name: c.Name, Checked: f.Has("channel", cid), NoSilent: h.noSilent(c)})
	}
	for _, p := range s.Probes {
		pid := strconv.FormatInt(p.ID, 10)
		c := GroupChoice{Value: pid, Name: p.Name, Checked: f.Has("probe", pid)}
		if c.Checked {
			v.InGroup++
		}
		v.Probes = append(v.Probes, c)
	}
	for _, e := range eventLabels {
		v.Events = append(v.Events, GroupChoice{Value: e.value, Name: l.T(e.text), Checked: f.Has("event", e.value)})
	}
	return v
}

func (h *Handler) groupForm(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	s := h.Config.Get()
	f := newForm("quiet_mode", "silent")
	f.Values["event"] = slices.Clone(config.Events)
	if len(s.Channels) == 1 {
		f.Values.Set("channel", strconv.FormatInt(s.Channels[0].ID, 10))
		if h.noSilent(s.Channels[0]) {
			f.Values.Set("quiet_mode", "defer")
		}
	}
	if id != 0 {
		if i := byID(s.Groups, id, groupIDOf); i >= 0 {
			f = h.groupValues(s, s.Groups[i])
		} else {
			ok = false
		}
	}
	if !ok {
		h.notFound(w, r)
		return
	}
	h.renderNotify(w, r, http.StatusOK, h.groupFormView(id, f), nil)
}

var groupFields = map[string]label{"name": {"name", i18n.K("name")}, "events": {"event", i18n.K("events")},
	"quiet_hours": {"quiet_from", i18n.K("quiet hours")}, "quiet_hours.mode": {"quiet_mode", i18n.K("quiet hours")}, "remind_every": {"remind", i18n.K("reminders")}}

var timeRe = regexp.MustCompile(`^([01]?[0-9]|2[0-3]):([0-5][0-9])$`)

func timeField(f *Form, name string) string {
	m := timeRe.FindStringSubmatch(f.Get(name))
	if m == nil {
		f.Fail(name, "quiet hours", "Enter a time like 23:00")
		return ""
	}
	return fmt.Sprintf("%02s:%s", m[1], m[2])
}

func (h *Handler) groupSave(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	f, err := h.readForm(w, r)
	if !ok || err != nil {
		h.fail(w, r, cmpErr(err, errNotFound))
		return
	}
	g := config.Group{ID: id, Name: f.Get("name")}
	if g.Name == "" {
		f.Fail("name", "name", "Enter a name")
	}
	for _, e := range config.Events {
		if f.Has("event", e) {
			g.Events = append(g.Events, e)
		}
	}
	if len(g.Events) == 0 {
		f.Fail("event", "events", "Select at least one event")
	}
	if f.Get("quiet_from") != "" || f.Get("quiet_to") != "" {
		g.QuietFrom, g.QuietTo, g.QuietMode = timeField(f, "quiet_from"), timeField(f, "quiet_to"), f.Get("quiet_mode")
		if g.QuietFrom != "" && g.QuietFrom == g.QuietTo {
			f.Fail("quiet_to", "quiet hours", "The start and end times are the same")
		}
	}
	if s := f.Get("remind"); s != "" {
		m, err := strconv.ParseFloat(strings.Replace(s, ",", ".", 1), 64)
		if err != nil || !(m >= 1 && m <= 7*24*60) {
			f.Fail("remind", "reminders", "Enter a number of minutes from 1 to 10080")
		} else {
			g.RemindEvery = int(m * 60)
		}
	}
	if f.OK() {
		var next *config.Snapshot
		next, err = h.update(r.Context(), func(s *config.Snapshot) error {
			for _, c := range s.Channels {
				if f.Has("channel", strconv.FormatInt(c.ID, 10)) {
					g.Channels = append(g.Channels, c.Name)
				}
			}
			if id == 0 {
				s.Groups = append(s.Groups, g)
				setMembers(s, f, g.Name)
				return nil
			}
			i := byID(s.Groups, id, groupIDOf)
			if i < 0 {
				return errNotFound
			}
			// Probes refer to a group by name.
			for j := range s.Probes {
				s.Probes[j].Notify = replaceName(s.Probes[j].Notify, s.Groups[i].Name, g.Name)
			}
			s.Groups[i] = g
			setMembers(s, f, g.Name)
			return nil
		})
		if err = f.addValidation(err, groupFields); err != nil {
			h.fail(w, r, err)
			return
		}
		if f.OK() {
			for _, x := range next.Groups {
				if x.Name == g.Name {
					id = x.ID
				}
			}
			seeOther(w, r, fmt.Sprintf("/admin/notify/groups/%d", id))
			return
		}
	}
	h.renderNotify(w, r, http.StatusUnprocessableEntity, h.groupFormView(id, f), nil)
}

// setMembers leaves only the checked probes in the group.
func setMembers(s *config.Snapshot, f *Form, name string) {
	if !f.On("members") { // a form without the list of probes
		return
	}
	for i := range s.Probes {
		p := &s.Probes[i]
		in, want := slices.Contains(p.Notify, name), f.Has("probe", strconv.FormatInt(p.ID, 10))
		if want && !in {
			p.Notify = append(slices.Clone(p.Notify), name)
		} else if in && !want {
			p.Notify = replaceName(p.Notify, name, "")
		}
	}
}

// replaceName changes a name in a list of references; an empty name removes the reference.
func replaceName(names []string, old, name string) []string {
	var out []string
	for _, n := range names {
		if n == old {
			n = name
		}
		if n != "" {
			out = append(out, n)
		}
	}
	return out
}

func (h *Handler) groupDeletePage(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r)
	s := h.Config.Get()
	i := byID(s.Groups, id, groupIDOf)
	if i < 0 {
		h.notFound(w, r)
		return
	}
	var silent []string
	for _, p := range s.Probes {
		if len(p.Notify) == 1 && p.Notify[0] == s.Groups[i].Name {
			silent = append(silent, p.Name)
		}
	}
	l := h.loc()
	text := l.T("The probes and channels will be kept.")
	if len(silent) > 0 {
		text = l.T("No one will be notified about these probes anymore: {probes}.", "probes", l.List(silent))
	}
	h.confirm(w, r, "admin/notify", Confirm{Title: l.T("Delete group {name}?", "name", s.Groups[i].Name), Text: text,
		Action: fmt.Sprintf("/admin/notify/groups/%d/delete", id), Button: l.T("Delete group"), Back: fmt.Sprintf("/admin/notify/groups/%d", id)})
}

func (h *Handler) groupDelete(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r)
	_, err := h.update(r.Context(), func(s *config.Snapshot) error {
		i := byID(s.Groups, id, groupIDOf)
		if i < 0 {
			return errNotFound
		}
		for j := range s.Probes {
			s.Probes[j].Notify = replaceName(s.Probes[j].Notify, s.Groups[i].Name, "")
		}
		s.Groups = slices.Delete(s.Groups, i, i+1)
		return nil
	})
	if err != nil {
		h.fail(w, r, err)
		return
	}
	seeOther(w, r, "/admin/notify/groups")
}

// Channel kinds in the form. The webhook field of Discord and Slack has the same name as the kind.
const (
	modeTelegram = "telegram"
	modeDiscord  = config.ServiceDiscord
	modeSlack    = config.ServiceSlack
	modeURL      = "url"
)

// ChannelFormView is the channel form. The saved token does not get into it.
type ChannelFormView struct {
	ID    int64
	Title string
	Form  *Form
	// TokenSaved and URLSaved mean the secret already exists and an empty field does not change it.
	TokenSaved   bool
	DiscordSaved bool
	SlackSaved   bool
	URLSaved     string // address without the secret
}

func channelValues(c config.Channel) *Form {
	f := newForm("name", c.Name, "mode", modeURL)
	if tg, ok := config.ParseTelegramURL(c.URL); ok {
		f.Values.Set("mode", modeTelegram)
		f.Values.Set("chats", strings.Join(tg.Chats, ", "))
	} else if service := config.WebhookService(c.URL); service != "" {
		f.Values.Set("mode", service)
	} else if strings.HasPrefix(c.URL, "env:") {
		f.Values.Set("url", c.URL)
	}
	return f
}

func (h *Handler) channelFormView(id int64, f *Form) ChannelFormView {
	s := h.Config.Get()
	v := ChannelFormView{ID: id, Title: h.loc().T("New channel"), Form: f}
	if i := byID(s.Channels, id, channelIDOf); i >= 0 {
		c := s.Channels[i]
		v.Title = h.loc().T("Channel {name}", "name", c.Name)
		if _, ok := config.ParseTelegramURL(c.URL); ok {
			v.TokenSaved = true
		} else if service := config.WebhookService(c.URL); service != "" {
			v.DiscordSaved, v.SlackSaved = service == modeDiscord, service == modeSlack
		} else if !strings.HasPrefix(c.URL, "env:") {
			v.URLSaved = config.DisplayURL(c.URL)
		}
	}
	// The secret from a form with an error stays on the server, only a key is sent to the page.
	for _, name := range []string{"token", modeDiscord, modeSlack} {
		if f.Get(name) != "" {
			f.Values.Set(name+"_ref", h.secrets.put(f.Get(name)))
		} else if _, ok := h.secrets.get(f.Get(name + "_ref")); !ok {
			f.Values.Del(name + "_ref")
		}
		f.Values.Del(name)
	}
	if u := f.Get("url"); u != "" && !strings.HasPrefix(u, "env:") {
		f.Values.Set("url_ref", h.secrets.put(u))
		f.Values.Del("url")
	} else if _, ok := h.secrets.get(f.Get("url_ref")); !ok {
		f.Values.Del("url_ref")
	}
	return v
}

func (h *Handler) channelForm(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	s := h.Config.Get()
	f := newForm("mode", modeTelegram)
	if id != 0 {
		if i := byID(s.Channels, id, channelIDOf); i >= 0 {
			f = channelValues(s.Channels[i])
		} else {
			ok = false
		}
	}
	if !ok {
		h.notFound(w, r)
		return
	}
	h.Render.Render(w, r, http.StatusOK, pageChannelForm, "admin/notify", h.channelFormView(id, f))
}

// typed returns the secret entered in the form now or before the error.
func (h *Handler) typed(f *Form, name string) string {
	if s := f.Get(name); s != "" {
		return s
	}
	s, _ := h.secrets.get(f.Get(name + "_ref"))
	return s
}

func splitChats(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ';' || r == ' ' || r == '\n' || r == '\t' || r == '\r' })
}

// channelURL builds the channel address from the form. saved is the current address, empty for a new channel.
func (h *Handler) channelURL(f *Form, saved string) string {
	switch mode := f.Get("mode"); mode {
	case modeDiscord, modeSlack:
		u := h.typed(f, mode)
		if u == "" && config.WebhookService(saved) == mode {
			return saved
		}
		switch {
		case u == "":
			f.Fail(mode, "webhook URL", "Enter the webhook URL")
		case config.WebhookService(u) == mode:
		case mode == modeDiscord:
			f.Fail(mode, "webhook URL", "A Discord webhook looks like https://discord.com/api/webhooks/…")
		default:
			f.Fail(mode, "webhook URL", "A Slack webhook looks like https://hooks.slack.com/services/…")
		}
		if !f.OK() && config.WebhookService(u) != mode {
			f.Values.Del(mode) // a wrong address is not kept for the next attempt
			f.Values.Del(mode + "_ref")
		}
		return config.ChannelURL(u)
	case modeURL:
		u := h.typed(f, "url")
		if u == "" && saved != "" {
			if _, tg := config.ParseTelegramURL(saved); !tg && config.WebhookService(saved) == "" && !strings.HasPrefix(saved, "env:") {
				return saved
			}
		}
		if u == "" {
			f.Fail("url", "address", "Enter a shoutrrr URL or env:NAME")
		}
		return config.ChannelURL(u)
	}
	old, hasOld := config.ParseTelegramURL(saved)
	tg := config.Telegram{Token: h.typed(f, "token"), Extra: old.Extra, Chats: splitChats(f.Get("chats"))}
	if tg.Token == "" && hasOld {
		tg.Token = old.Token
	}
	switch {
	case tg.Token == "":
		f.Fail("token", "bot token", "Enter the bot token")
	case !config.ValidTelegramToken(tg.Token):
		f.Fail("token", "bot token", "A token looks like 123456789:AAE… and is issued by @BotFather")
	}
	if len(tg.Chats) == 0 {
		f.Fail("chats", "chat ID", "Enter a chat_id or click “Find chatId”")
	}
	for _, c := range tg.Chats {
		if !config.ValidTelegramChat(c) {
			f.Fail("chats", "chat ID", "Enter a number like 123456789 or -1001234567890, or a channel @name")
		}
	}
	return tg.URL()
}

func (h *Handler) channelSave(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	f, err := h.readForm(w, r)
	if !ok || err != nil {
		h.fail(w, r, cmpErr(err, errNotFound))
		return
	}
	c := config.Channel{ID: id, Name: f.Get("name")}
	if c.Name == "" {
		f.Fail("name", "name", "Enter a name")
	}
	var refs []string
	for _, name := range []string{"token", modeDiscord, modeSlack, "url"} {
		refs = append(refs, f.Get(name+"_ref"))
	}
	_, err = h.update(r.Context(), func(s *config.Snapshot) error {
		i, saved := -1, ""
		if id != 0 {
			if i = byID(s.Channels, id, channelIDOf); i < 0 {
				return errNotFound
			}
			saved = s.Channels[i].URL
		}
		if c.URL = h.channelURL(f, saved); !f.OK() {
			return errInvalid
		}
		if c.Type = scheme(h.resolve(c.URL)); c.Type == "" && i >= 0 {
			c.Type = s.Channels[i].Type
		}
		if i < 0 {
			s.Channels = append(s.Channels, c)
			return nil
		}
		// Groups refer to a channel by name.
		for j := range s.Groups {
			s.Groups[j].Channels = replaceName(s.Groups[j].Channels, s.Channels[i].Name, c.Name)
		}
		s.Channels[i] = c
		return nil
	})
	if !errors.Is(err, errInvalid) {
		urlField := label{"url", i18n.K("address")}
		switch mode := f.Get("mode"); mode {
		case modeURL:
		case modeDiscord, modeSlack:
			urlField = label{mode, i18n.K("webhook URL")}
		default:
			urlField = label{"token", i18n.K("bot token")}
		}
		if err = f.addValidation(err, map[string]label{"name": {"name", i18n.K("name")}, "url": urlField}); err != nil {
			h.fail(w, r, err)
			return
		}
	}
	if !f.OK() {
		h.invalid(w, r, pageChannelForm, "admin/notify", h.channelFormView(id, f))
		return
	}
	for _, ref := range refs {
		h.secrets.drop(ref)
	}
	h.WakeOutbox()
	seeOther(w, r, "/admin/notify/channels")
}

func (h *Handler) channelTest(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r)
	s := h.Config.Get()
	i := byID(s.Channels, id, channelIDOf)
	if i < 0 {
		h.notFound(w, r)
		return
	}
	c := s.Channels[i]
	ctx, cancel := contextTimeout(r, testTimeout)
	defer cancel()
	l := h.loc()
	n := &Notice{Kind: "up", Title: l.T("Test sent."), Text: l.T("Channel “{name}” accepted the message.", "name", c.Name)}
	if err := h.Notifier.Send(ctx, c.URL, notify.Message{Kind: notify.KindTest, Title: l.T("Test of channel “{name}”", "name", c.Name),
		Text: l.T("Ductdash can write here.")}); err != nil {
		// The channel error is already without the token: notify removes it.
		n = &Notice{Kind: "down", Title: l.T("Test not sent."), Text: l.T("Channel “{name}”: {error}.", "name", c.Name, "error", sendError(l, err.Error()))}
	} else {
		if err := h.Store.ClearChannelFailure(ctx, c.ID, h.Clock.Now()); err != nil {
			h.Log.ErrorContext(r.Context(), "clearing the channel failure", "err", err)
		}
		h.WakeOutbox()
		h.Tracker.Touch()
	}
	w.Header().Set("HX-Push-Url", "false")
	h.renderNotify(w, r, http.StatusOK, h.firstGroup(), n)
}

func (h *Handler) channelDeletePage(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r)
	s := h.Config.Get()
	i := byID(s.Channels, id, channelIDOf)
	if i < 0 {
		h.notFound(w, r)
		return
	}
	name := s.Channels[i].Name
	var groups []string
	for _, g := range s.Groups {
		if slices.Contains(g.Channels, name) {
			groups = append(groups, g.Name)
		}
	}
	l := h.loc()
	text := l.T("No group sends to it.")
	if len(groups) > 0 {
		text = l.T("These groups will stop sending to it: {groups}. Queued messages will be deleted too.", "groups", quoted(l, groups))
	}
	h.confirm(w, r, "admin/notify", Confirm{Title: l.T("Delete channel {name}?", "name", name), Text: text,
		Action: fmt.Sprintf("/admin/notify/channels/%d/delete", id), Button: l.T("Delete channel"), Back: fmt.Sprintf("/admin/notify/channels/%d", id)})
}

func (h *Handler) channelDelete(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r)
	_, err := h.update(r.Context(), func(s *config.Snapshot) error {
		i := byID(s.Channels, id, channelIDOf)
		if i < 0 {
			return errNotFound
		}
		for j := range s.Groups {
			s.Groups[j].Channels = replaceName(s.Groups[j].Channels, s.Channels[i].Name, "")
		}
		s.Channels = slices.Delete(s.Channels, i, i+1)
		return nil
	})
	if err != nil {
		h.fail(w, r, err)
		return
	}
	seeOther(w, r, "/admin/notify/channels")
}

// ChatsView is the "Find chatId" dialog.
type ChatsView struct {
	ID      string
	Bot     string
	Version int
	Error   string
	Total   int
	Chats   []ChatRow
	Dialog  bool // a dialog; otherwise a separate page without JavaScript
	Ended   bool
}

// ChatRow is a chat that was found.
type ChatRow struct {
	ID       int64
	Title    string
	Type     string
	Messages int
}

var chatTypes = map[string]string{"private": i18n.K("chat|private chat"), "group": i18n.K("chat|group"),
	"supergroup": i18n.K("chat|group"), "channel": i18n.K("chat|channel")}

func chatsView(loc *i18n.Locale, l notify.ChatList, dialog bool) ChatsView {
	v := ChatsView{ID: l.ID, Bot: l.Bot, Version: l.Version, Dialog: dialog}
	if l.Err != nil {
		v.Error = loc.T(l.Err.Error())
	}
	for _, c := range l.Chats {
		row := ChatRow{ID: c.ID, Title: c.Title, Type: loc.T(chatTypes[c.Type]), Messages: c.Messages}
		if row.Title == "" && c.Username != "" {
			row.Title = "@" + c.Username
		}
		v.Total += c.Messages
		v.Chats = append(v.Chats, row)
	}
	return v
}

// chatToken takes the token from the form, or from the saved channel if the field is empty.
func (h *Handler) chatToken(f *Form) string {
	if t := h.typed(f, "token"); t != "" {
		return t
	}
	id, _ := strconv.ParseInt(f.Get("id"), 10, 64)
	s := h.Config.Get()
	if i := byID(s.Channels, id, channelIDOf); i >= 0 {
		if tg, ok := config.ParseTelegramURL(h.resolve(s.Channels[i].URL)); ok {
			return tg.Token
		}
	}
	return ""
}

// chatsStart opens the chat search dialog using the token from the form.
func (h *Handler) chatsStart(w http.ResponseWriter, r *http.Request) {
	f, err := h.readForm(w, r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	dialog := forDialog(r)
	var v ChatsView
	switch token := h.chatToken(f); {
	case token == "":
		v.Error = h.loc().T("Enter the bot token first. It is issued by @BotFather")
	case !config.ValidTelegramToken(token):
		v.Error = h.loc().T("A token looks like 123456789:AAE… and is issued by @BotFather")
	default:
		l, err := h.Chats.Start(r.Context(), token)
		if err != nil {
			v.Error = h.loc().T(err.Error()) // FinderError: there is no token in the text
			break
		}
		if !dialog {
			seeOther(w, r, "/admin/notify/chats/"+l.ID)
			return
		}
		v = chatsView(h.loc(), l, true)
	}
	v.Dialog = dialog
	h.renderChats(w, r, v)
}

// chatsPoll gets new messages. The dialog asks once a second, and without changes
// it gets 204 and is not redrawn.
func (h *Handler) chatsPoll(w http.ResponseWriter, r *http.Request) {
	l, ok := h.Chats.Poll(r.Context(), chi.URLParam(r, "search"))
	dialog := isHTMX(r) && r.Header.Get("HX-Target") == "chats"
	v := chatsView(h.loc(), l, dialog)
	if !ok {
		v.Ended, v.Error = true, h.loc().T("The search stopped after half an hour. Close the window and start again")
	}
	if !dialog {
		h.renderChats(w, r, v)
		return
	}
	if ok && r.URL.Query().Get("v") == strconv.Itoa(v.Version) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	h.fragment(w, r, pageChats, "chat-list", v)
}

func (h *Handler) renderChats(w http.ResponseWriter, r *http.Request, v ChatsView) {
	if v.Dialog {
		h.fragment(w, r, pageChats, "chats", v)
		return
	}
	h.Render.Render(w, r, http.StatusOK, pageChats, "admin/notify", v)
}
