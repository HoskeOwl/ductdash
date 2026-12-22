package admin

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/dashboard"
	"github.com/HoskeOwl/ductdash/internal/i18n"
	"github.com/HoskeOwl/ductdash/internal/icons"
)

const (
	pageCards = "admin/cards"
	// maxField и maxFields ограничивают текстовые поля формы.
	maxField  = 64 << 10
	maxFields = 100
	// maxUploadBody — сколько читать из запроса: слишком большой файл дочитывается и отбрасывается,
	// чтобы показать ошибку в форме и не потерять остальные поля.
	maxUploadBody = 64 << 20
)

// CardsView — страница «Карточки и разделы».
type CardsView struct {
	Sections []SectionRow
	New      *Form // форма нового раздела
	Error    string
}

// SectionRow — раздел в списке.
type SectionRow struct {
	ID          int64
	Name        string
	First, Last bool
	Rename      *Form // не nil — открыто переименование
	Cards       []CardRow
}

// CardRow — карточка в списке.
type CardRow struct {
	ID          int64
	Name        string
	Description string
	Tile        dashboard.Card
	First, Last bool
}

func (h *Handler) cardsView() CardsView {
	s := h.Config.Get()
	v := CardsView{New: newForm()}
	for i, sec := range s.Sections {
		row := SectionRow{ID: sec.ID, Name: sec.Name, First: i == 0, Last: i == len(s.Sections)-1}
		for j, c := range sec.Cards {
			row.Cards = append(row.Cards, CardRow{ID: c.ID, Name: c.Name, Description: c.Description,
				Tile: dashboard.NewCard(c, h.Icons), First: j == 0, Last: j == len(sec.Cards)-1})
		}
		v.Sections = append(v.Sections, row)
	}
	return v
}

func (h *Handler) cards(w http.ResponseWriter, r *http.Request) {
	v := h.cardsView()
	if id, err := strconv.ParseInt(r.URL.Query().Get("rename"), 10, 64); err == nil {
		for i := range v.Sections {
			if v.Sections[i].ID == id {
				v.Sections[i].Rename = newForm("name", v.Sections[i].Name)
			}
		}
	}
	h.Render.Render(w, r, http.StatusOK, pageCards, "admin/cards", v)
}

func (h *Handler) sectionSave(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	f, err := h.readForm(w, r)
	if !ok || err != nil {
		h.fail(w, r, cmpErr(err, errNotFound))
		return
	}
	name := f.Get("name")
	if name == "" {
		f.Fail("name", "name", "Enter a name")
	} else {
		_, err = h.update(r.Context(), func(s *config.Snapshot) error {
			if id == 0 {
				s.Sections = append(s.Sections, config.Section{Name: name})
				return nil
			}
			i := byID(s.Sections, id, sectionIDOf)
			if i < 0 {
				return errNotFound
			}
			s.Sections[i].Name = name
			return nil
		})
		if err != nil {
			err = f.addValidation(err, map[string]label{"name": {"name", i18n.K("name")}})
		}
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if !f.OK() {
		v := h.cardsView()
		if id == 0 {
			v.New = f
		}
		for i := range v.Sections {
			if v.Sections[i].ID == id {
				v.Sections[i].Rename = f
			}
		}
		h.invalid(w, r, pageCards, "admin/cards", v)
		return
	}
	seeOther(w, r, "/admin/cards")
}

func (h *Handler) sectionDeletePage(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r)
	s := h.Config.Get()
	i := byID(s.Sections, id, sectionIDOf)
	if i < 0 {
		h.notFound(w, r)
		return
	}
	l := h.loc()
	text := l.T("It has no cards.")
	if n := len(s.Sections[i].Cards); n > 0 {
		text = l.T("Its cards will be deleted too: {n}. Probes will stay in monitoring.", "n", n)
	}
	h.confirm(w, r, "admin/cards", Confirm{Title: l.T("Delete section {name}?", "name", s.Sections[i].Name), Text: text,
		Action: fmt.Sprintf("/admin/sections/%d/delete", id), Button: l.T("Delete section"), Back: "/admin/cards"})
}

func (h *Handler) sectionDelete(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r)
	_, err := h.update(r.Context(), func(s *config.Snapshot) error {
		i := byID(s.Sections, id, sectionIDOf)
		if i < 0 {
			return errNotFound
		}
		s.Sections = slices.Delete(s.Sections, i, i+1)
		return nil
	})
	if err != nil {
		h.fail(w, r, err)
		return
	}
	seeOther(w, r, "/admin/cards")
}

// reorder меняет порядок. Стрелки присылают move=card-12-up, перетаскивание — order
// с полным списком: «раздел:карточка,карточка;раздел:…».
func (h *Handler) reorder(w http.ResponseWriter, r *http.Request) {
	f, err := h.readForm(w, r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	_, err = h.update(r.Context(), func(s *config.Snapshot) error {
		if order := f.Get("order"); order != "" {
			return applyOrder(s, order)
		}
		return applyMove(s, f.Get("move"))
	})
	if errors.Is(err, errStale) || errors.Is(err, errNotFound) {
		v := h.cardsView()
		v.Error = h.loc().T(staleOrder)
		h.invalid(w, r, pageCards, "admin/cards", v)
		return
	}
	var ve config.ValidationError
	if errors.As(err, &ve) {
		v := h.cardsView()
		v.Error = h.loc().T("This section already has a card with this name.")
		h.invalid(w, r, pageCards, "admin/cards", v)
		return
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	seeOther(w, r, "/admin/cards")
}

// staleOrder — ответ на перестановку со страницы, которая успела устареть.
var staleOrder = i18n.K("The list was changed in another tab. The new order is shown here, try again.")

var errStale = errors.New("the list on the page is out of date")

// parseMove разбирает нажатие стрелки: «card-12-up» — что, id и сдвиг.
func parseMove(move string) (kind string, id int64, d int, err error) {
	p := strings.Split(move, "-")
	if len(p) != 3 || (p[2] != "up" && p[2] != "down") {
		return "", 0, 0, badRequest("Invalid request")
	}
	id, err = strconv.ParseInt(p[1], 10, 64)
	if err != nil {
		return "", 0, 0, badRequest("Invalid request")
	}
	d = 1
	if p[2] == "up" {
		d = -1
	}
	return p[0], id, d, nil
}

// orderPart — список из запроса перетаскивания: раздел или блок и его элементы.
type orderPart struct {
	id    int64
	items []int64
}

// parseOrder разбирает «раздел:карточка,карточка;раздел:…».
func parseOrder(order string) ([]orderPart, error) {
	var out []orderPart
	for part := range strings.SplitSeq(order, ";") {
		head, list, ok := strings.Cut(part, ":")
		id, err := strconv.ParseInt(head, 10, 64)
		if !ok || err != nil {
			return nil, badRequest("Invalid request")
		}
		op := orderPart{id: id}
		for s := range strings.SplitSeq(list, ",") {
			if s == "" {
				continue
			}
			item, err := strconv.ParseInt(s, 10, 64)
			if err != nil {
				return nil, badRequest("Invalid request")
			}
			op.items = append(op.items, item)
		}
		out = append(out, op)
	}
	return out, nil
}

func applyMove(s *config.Snapshot, move string) error {
	kind, id, d, err := parseMove(move)
	if err != nil {
		return err
	}
	switch kind {
	case "section":
		i := byID(s.Sections, id, sectionIDOf)
		if i < 0 {
			return errNotFound
		}
		if j := i + d; j >= 0 && j < len(s.Sections) {
			s.Sections[i], s.Sections[j] = s.Sections[j], s.Sections[i]
		}
	case "card":
		i, j, ok := findCard(s, id)
		if !ok {
			return errNotFound
		}
		cards := s.Sections[i].Cards
		if k := j + d; k >= 0 && k < len(cards) {
			cards[j], cards[k] = cards[k], cards[j]
		}
	default:
		return badRequest("Invalid request")
	}
	return nil
}

// applyOrder расставляет карточки по списку. В списке должны быть ровно все разделы и карточки
// по одному разу: иначе страница устарела и перестановка потеряла бы чужое изменение.
func applyOrder(s *config.Snapshot, order string) error {
	parts, err := parseOrder(order)
	if err != nil {
		return err
	}
	secs := map[int64]config.Section{}
	cards := map[int64]config.Card{}
	for _, sec := range s.Sections {
		for _, c := range sec.Cards {
			cards[c.ID] = c
		}
		secs[sec.ID] = sec
	}
	var out []config.Section
	for _, part := range parts {
		sec, ok := secs[part.id]
		if !ok {
			return errStale
		}
		delete(secs, part.id)
		sec.Cards = nil
		for _, cid := range part.items {
			c, ok := cards[cid]
			if !ok {
				return errStale
			}
			delete(cards, cid)
			sec.Cards = append(sec.Cards, c)
		}
		out = append(out, sec)
	}
	if len(secs) > 0 || len(cards) > 0 {
		return errStale
	}
	s.Sections = out
	return nil
}

// CardFormView — форма карточки.
type CardFormView struct {
	ID       int64
	Title    string
	Form     *Form
	Sections []config.Section
	Icons    []IconChoice
	Colors   []ColorChoice
	Custom   CustomColor
	Own      *OwnIcon
	Preview  dashboard.Card
}

// IconChoice — встроенная иконка в сетке.
type IconChoice struct {
	Value, Label string
	Tile         dashboard.Card // ради SVG
}

// ColorChoice — готовый цвет плитки.
type ColorChoice struct{ Value, Label string }

// CustomColor — цвет не из палитры.
type CustomColor struct {
	Checked bool
	Swatch  string // #rrggbb или пусто, если своего цвета ещё нет
	Text    string // запись выбранного цвета в текстовом поле
}

// customColor — значение переключателя цвета, при котором сам цвет лежит в текстовом поле.
// Скрипт подставляет вместо него готовый #rrggbb: запись вида rgb() или tomato разбирает браузер.
const customColor = "custom"

// formColor возвращает цвет плитки из формы. Верность записи не проверяется.
func formColor(f *Form) string {
	c := f.Get("color")
	if c == customColor {
		c = f.Get("color_css")
	}
	return config.NormalizeColor(c)
}

// OwnIcon — своя иконка карточки.
type OwnIcon struct {
	Name    string
	URL     string
	Size    string
	Missing bool // в настройках есть, на диске нет
}

// iconOrder и iconLabels — порядок и подписи сетки иконок, как на макете.
var iconOrder = []struct{ name, label string }{
	{"folder", i18n.K("Folder")}, {"media", i18n.K("Video")}, {"photo", i18n.K("Photos")}, {"music", i18n.K("Music")}, {"book", i18n.K("Book")}, {"lock", i18n.K("Lock")},
	{"git", i18n.K("Repository")}, {"document", i18n.K("Document")}, {"home", i18n.K("Home")}, {"router", i18n.K("Router")}, {"shield", i18n.K("Shield")},
	{"nas", i18n.K("Storage")}, {"camera", i18n.K("Camera")}, {"database", i18n.K("Database")}, {"server", i18n.K("Server")}, {"globe", i18n.K("Website")},
	{"mail", i18n.K("Mail")}, {"calendar", i18n.K("Calendar")}, {"bookmark", i18n.K("Bookmark")},
}

var palette = []ColorChoice{
	{"#a1dbff", i18n.K("Sky blue")}, {"#8fe9e0", i18n.K("Turquoise")}, {"#cdeb8b", i18n.K("Lime")}, {"#ffe08a", i18n.K("Yellow")},
	{"#ffd9b0", i18n.K("Peach")}, {"#ffb3d9", i18n.K("Pink")}, {"#c3b5f8", i18n.K("Lavender")}, {"#d3d1e4", i18n.K("Gray")},
}

const defaultIcon = icons.BuiltinPrefix + icons.Fallback

func (h *Handler) cardFormView(id int64, f *Form) CardFormView {
	s, l := h.Config.Get(), h.loc()
	v := CardFormView{ID: id, Title: l.T("New card"), Form: f, Sections: s.Sections}
	for _, c := range palette {
		v.Colors = append(v.Colors, ColorChoice{c.Value, l.T(c.Label)})
	}
	if i, j, ok := findCard(s, id); ok {
		c := s.Sections[i].Cards[j]
		v.Title = l.T("Card {name}", "name", c.Name)
		if icons.IsOwnName(c.Icon) {
			own := &OwnIcon{Name: c.Icon, Missing: true}
			if size, ok := h.Icons.Size(c.Icon); ok {
				own.Missing, own.Size = false, l.T("{n} KB", "n", max(1, (size+512)/1024))
				own.URL = dashboard.NewCard(c, h.Icons).ImageURL
			}
			v.Own = own
		}
	}
	for _, ic := range iconOrder {
		v.Icons = append(v.Icons, IconChoice{Value: icons.BuiltinPrefix + ic.name, Label: l.T(ic.label),
			Tile: dashboard.NewCard(config.Card{Icon: icons.BuiltinPrefix + ic.name}, h.Icons)})
	}
	c := formColor(f)
	v.Custom.Text = c
	if f.Get("color") == customColor {
		v.Custom.Checked, v.Custom.Text = true, f.Get("color_css")
	} else {
		v.Custom.Checked = c != "" && !slices.ContainsFunc(palette, func(p ColorChoice) bool { return p.Value == c })
	}
	if v.Custom.Checked && config.ValidColor(c) {
		v.Custom.Swatch = c
	}
	v.Preview = h.preview(f)
	return v
}

// preview рисует карточку так, как она будет выглядеть на главной.
func (h *Handler) preview(f *Form) dashboard.Card {
	c := config.Card{Name: f.Get("name"), Description: f.Get("description"), Color: formColor(f), Icon: f.Get("icon")}
	if c.Name == "" {
		c.Name = h.loc().T("Name")
	}
	if !icons.Valid(c.Icon) {
		c.Icon = defaultIcon
	}
	if !config.ValidColor(c.Color) {
		c.Color = ""
	}
	return dashboard.NewCard(c, h.Icons)
}

func (h *Handler) cardPreview(w http.ResponseWriter, r *http.Request) {
	f, err := h.readForm(w, r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.fragment(w, r, "admin/card_form", "card-preview", h.preview(f))
}

func (h *Handler) cardForm(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	s := h.Config.Get()
	f := newForm("icon", defaultIcon, "color", palette[0].Value, "section", r.URL.Query().Get("section"))
	if id != 0 {
		i, j, found := findCard(s, id)
		ok = ok && found
		if ok {
			c := s.Sections[i].Cards[j]
			icon, color := c.Icon, c.Color
			if icon == "" {
				icon = defaultIcon
			}
			if color == "" {
				color = palette[len(palette)-1].Value
			}
			f = newForm("name", c.Name, "section", strconv.FormatInt(s.Sections[i].ID, 10), "url", c.URL,
				"description", c.Description, "icon", icon, "color", color)
		}
	}
	if !ok {
		h.notFound(w, r)
		return
	}
	h.Render.Render(w, r, http.StatusOK, "admin/card_form", "admin/cards", h.cardFormView(id, f))
}

var cardFields = map[string]label{"name": {"name", i18n.K("name")}, "url": {"url", i18n.K("link")},
	"color": {"color", i18n.K("color")}, "icon": {"file", i18n.K("icon")}}

func (h *Handler) cardSave(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	f, file, err := h.readUpload(w, r)
	if !ok || err != nil {
		h.fail(w, r, cmpErr(err, errNotFound))
		return
	}
	if err := h.saveCard(r, id, f, file); err != nil {
		h.fail(w, r, err)
		return
	}
	if !f.OK() {
		if file != nil && f.Err("file") == "" {
			// Браузер не даёт вернуть выбранный файл в форму.
			f.Fail("file", "icon", "Choose the icon file again")
		}
		h.invalid(w, r, "admin/card_form", "admin/cards", h.cardFormView(id, f))
		return
	}
	if f.On("drop_icon") && id != 0 {
		seeOther(w, r, fmt.Sprintf("/admin/cards/%d", id))
		return
	}
	seeOther(w, r, "/admin/cards")
}

// saveCard проверяет форму и сохраняет карточку. Ошибки полей остаются в f.
func (h *Handler) saveCard(r *http.Request, id int64, f *Form, file *upload) error {
	ctx := r.Context()
	card := config.Card{Name: f.Get("name"), URL: f.Get("url"), Description: f.Get("description"), Color: formColor(f)}
	if card.Name == "" {
		f.Fail("name", "name", "Enter a name")
	}
	checkLink(f, cardFields["url"])
	if f.Get("color") == customColor && !config.ValidColor(card.Color) {
		f.Fail("color", "color", "Enter a color like #7b5cff")
	}
	secID, _ := strconv.ParseInt(f.Get("section"), 10, 64)
	newSection := f.Get("new_section")

	s := h.Config.Get()
	oldIcon := ""
	if id != 0 {
		i, j, ok := findCard(s, id)
		if !ok {
			return errNotFound
		}
		oldIcon = s.Sections[i].Cards[j].Icon
	}
	switch icon := f.Get("icon"); {
	case f.On("drop_icon"):
		card.Icon, file = defaultIcon, nil
	case icons.IsOwnName(icon) && icon != oldIcon:
		card.Icon = defaultIcon // чужую иконку по имени подставить нельзя
	default:
		card.Icon = icon
	}
	if card.Icon == "" {
		card.Icon = defaultIcon
	}

	var pending *icons.Pending
	var ext string
	if file != nil {
		var data []byte
		var err error
		if file.tooBig {
			err = icons.ErrTooBig
		} else {
			ext, data, err = icons.Prepare(file.name, file.data)
		}
		var ue icons.UploadError
		switch {
		case errors.As(err, &ue):
			f.Fail("file", "icon", string(ue))
		case err != nil:
			return err
		case f.OK():
			if pending, err = h.Icons.WriteTemp(data); err != nil {
				return err
			}
			defer pending.Discard()
		}
	}
	if !f.OK() {
		return nil
	}

	put := func(s *config.Snapshot, c config.Card) error {
		to := byID(s.Sections, secID, sectionIDOf)
		if to < 0 && newSection != "" {
			to = slices.IndexFunc(s.Sections, func(x config.Section) bool { return x.Name == newSection })
			if to < 0 {
				to = len(s.Sections)
				s.Sections = append(s.Sections, config.Section{Name: newSection})
			}
		}
		if to < 0 {
			return errNoSection
		}
		if id != 0 {
			from, j, ok := findCard(s, id)
			if !ok {
				return errNotFound
			}
			c.ID = id
			if from == to {
				s.Sections[to].Cards[j] = c
				return nil
			}
			s.Sections[from].Cards = slices.Delete(s.Sections[from].Cards, j, j+1)
		}
		s.Sections[to].Cards = append(s.Sections[to].Cards, c)
		return nil
	}
	handle := func(err error) error {
		if errors.Is(err, errNoSection) {
			if len(h.Config.Get().Sections) == 0 {
				f.Fail("new_section", "section", "Enter a section name")
			} else {
				f.Fail("section", "section", "Choose a section")
			}
			return nil
		}
		return f.addValidation(err, cardFields)
	}

	if pending == nil {
		if _, err := h.update(ctx, func(s *config.Snapshot) error { return put(s, card) }); err != nil {
			return handle(err)
		}
		return nil
	}

	if id == 0 {
		// Имя файла содержит id, а он появится после сохранения: сначала карточка со встроенной иконкой.
		var last config.Card
		next, err := h.update(ctx, func(s *config.Snapshot) error {
			c := card
			c.Icon = defaultIcon
			return put(s, c)
		})
		if err != nil {
			return handle(err)
		}
		for _, sec := range next.Sections {
			for _, c := range sec.Cards {
				if c.ID > last.ID {
					last = c
				}
			}
		}
		id = last.ID
	}
	name := icons.OwnName(id, ext)
	card.Icon = name
	if name != oldIcon {
		// Новый файл пишется до сохранения, старый удаляется после: при ошибке остаётся прежняя иконка.
		if err := pending.Commit(name); err != nil {
			return err
		}
		if _, err := h.update(ctx, func(s *config.Snapshot) error { return put(s, card) }); err != nil {
			if rerr := h.Icons.Remove(name); rerr != nil {
				h.Log.ErrorContext(ctx, "deleting icon", "name", name, "err", rerr)
			}
			return handle(err)
		}
		return nil
	}
	// Имя то же самое: старый файл можно заменить, только когда карточка уже сохранена.
	if _, err := h.update(ctx, func(s *config.Snapshot) error { return put(s, card) }); err != nil {
		return handle(err)
	}
	if err := pending.Commit(name); err != nil {
		return err
	}
	h.Tracker.ReloadPages() // у иконки новая версия, а страницы уже перерисовались со старой
	return nil
}

var errNoSection = errors.New("no section selected")

func (h *Handler) cardDeletePage(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r)
	s := h.Config.Get()
	i, j, ok := findCard(s, id)
	if !ok {
		h.notFound(w, r)
		return
	}
	c := s.Sections[i].Cards[j]
	l := h.loc()
	var text []string
	if icons.IsOwnName(c.Icon) {
		text = append(text, l.T("The card's custom icon will be deleted too."))
	}
	if slices.ContainsFunc(s.Probes, func(p config.Probe) bool { return p.Name == c.Name }) {
		text = append(text, l.T("Probe {name} will stay in monitoring.", "name", c.Name))
	}
	if len(text) == 0 {
		text = append(text, l.T("The card will disappear from the homepage."))
	}
	h.confirm(w, r, "admin/cards", Confirm{Title: l.T("Delete card {name}?", "name", c.Name), Text: strings.Join(text, " "),
		Action: fmt.Sprintf("/admin/cards/%d/delete", id), Button: l.T("Delete card"), Back: fmt.Sprintf("/admin/cards/%d", id)})
}

func (h *Handler) cardDelete(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r)
	_, err := h.update(r.Context(), func(s *config.Snapshot) error {
		i, j, ok := findCard(s, id)
		if !ok {
			return errNotFound
		}
		s.Sections[i].Cards = slices.Delete(s.Sections[i].Cards, j, j+1)
		return nil
	})
	if err != nil {
		h.fail(w, r, err)
		return
	}
	seeOther(w, r, "/admin/cards")
}

// checkLink проверяет адрес http(s) и подсказывает, что исправить.
func checkLink(f *Form, l label) {
	s := f.Get(l.name)
	u, err := url.Parse(s)
	switch {
	case s == "":
		f.Fail(l.name, l.text, "Enter an address")
	case !strings.HasPrefix(strings.ToLower(s), "http://") && !strings.HasPrefix(strings.ToLower(s), "https://"):
		f.Fail(l.name, l.text, "Add http:// or https:// at the beginning")
	case err != nil || u.Host == "":
		f.Fail(l.name, l.text, "Enter an address like https://example.com")
	}
}

func cmpErr(err, def error) error {
	if err != nil {
		return err
	}
	return def
}

// readForm читает обычную форму.
func (h *Handler) readForm(w http.ResponseWriter, r *http.Request) (*Form, error) {
	f, _, err := h.readUpload(w, r)
	return f, err
}

// upload — загруженный файл.
type upload struct {
	name   string
	data   []byte
	tooBig bool
}

// readUpload читает форму с файлом или без него. Файл больше предела не хранится в памяти,
// но остальные поля при этом не теряются.
func (h *Handler) readUpload(w http.ResponseWriter, r *http.Request) (*Form, *upload, error) {
	return h.readMultipart(w, r, icons.MaxUpload)
}

func (h *Handler) readMultipart(w http.ResponseWriter, r *http.Request, limit int64) (*Form, *upload, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBody)
	bad := badRequest("Could not read the form")
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		if err := r.ParseForm(); err != nil {
			return nil, nil, bad
		}
		return &Form{Values: r.PostForm, l: h.loc()}, nil, nil
	}
	mr, err := r.MultipartReader()
	if err != nil {
		return nil, nil, bad
	}
	f := h.newForm()
	var file *upload
	for range maxFields {
		p, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			return f, file, nil
		}
		if err != nil {
			return nil, nil, bad
		}
		if p.FileName() == "" {
			b, err := io.ReadAll(io.LimitReader(p, maxField+1))
			if err != nil || len(b) > maxField {
				return nil, nil, bad
			}
			// Пустое поле файла браузер присылает с пустым именем.
			if p.FormName() != "file" {
				f.Values.Add(p.FormName(), string(b))
			}
			continue
		}
		b, err := io.ReadAll(io.LimitReader(p, limit+1))
		if err != nil {
			return nil, nil, bad
		}
		file = &upload{name: p.FileName(), data: b}
		if int64(len(b)) > limit {
			file.tooBig, file.data = true, nil
			if _, err := io.Copy(io.Discard, p); err != nil {
				return nil, nil, bad
			}
		}
	}
	return nil, nil, bad
}
