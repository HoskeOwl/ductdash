package admin

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/HoskeOwl/ductdash/internal/config"
	"github.com/HoskeOwl/ductdash/internal/i18n"
	"github.com/HoskeOwl/ductdash/internal/state"
)

const pageProbes = "admin/probes"

// ProbesView is the "Probes" page: probes by block in the same order as in monitoring.
type ProbesView struct {
	Blocks []BlockRow
	Named  bool  // there is at least one block: probes outside blocks get a heading
	New    *Form // new block form
	Error  string
}

// BlockRow is a block in the list. ID 0 means probes outside blocks, they are always last.
type BlockRow struct {
	ID          int64
	Name        string
	First, Last bool
	Rename      *Form // not nil means renaming is open
	Probes      []ProbeRow
}

// ProbeRow is a probe in the list.
type ProbeRow struct {
	ID          int64
	Name        string
	Type        string // HTTP, gRPC
	Address     string // without the scheme
	Interval    string
	Groups      string // notification groups
	Status      state.Status
	First, Last bool
}

func (h *Handler) probesView() ProbesView {
	s, l := h.Config.Get(), h.loc()
	v := ProbesView{Named: len(s.Blocks) > 0, New: newForm()}
	for i, b := range s.ProbesByBlock() {
		row := BlockRow{ID: b.ID, Name: b.Name, First: i == 0, Last: i == len(s.Blocks)-1}
		for j, p := range b.Probes {
			pr := ProbeRow{ID: p.ID, Name: p.Name, Type: typeName(p.Type), Address: shortAddress(p.Target),
				Interval: l.T("{n} s", "n", int(s.ProbeInterval(p)/time.Second)), Groups: l.List(p.Notify),
				Status: state.Unknown, First: j == 0, Last: j == len(b.Probes)-1}
			if t, ok := h.Tracker.Get(p.ID); ok {
				pr.Status = t.Status
			}
			row.Probes = append(row.Probes, pr)
		}
		v.Blocks = append(v.Blocks, row)
	}
	return v
}

func (h *Handler) probes(w http.ResponseWriter, r *http.Request) {
	v := h.probesView()
	if id, err := strconv.ParseInt(r.URL.Query().Get("rename"), 10, 64); err == nil && id != 0 {
		for i := range v.Blocks {
			if v.Blocks[i].ID == id {
				v.Blocks[i].Rename = newForm("name", v.Blocks[i].Name)
			}
		}
	}
	h.Render.Render(w, r, http.StatusOK, pageProbes, "admin/probes", v)
}

func blockIDOf(b config.Block) int64 { return b.ID }

func (h *Handler) blockSave(w http.ResponseWriter, r *http.Request) {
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
				s.Blocks = append(s.Blocks, config.Block{Name: name})
				return nil
			}
			i := byID(s.Blocks, id, blockIDOf)
			if i < 0 {
				return errNotFound
			}
			renameBlock(s, i, name)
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
		v := h.probesView()
		if id == 0 {
			v.New = f
		}
		for i := range v.Blocks {
			if id != 0 && v.Blocks[i].ID == id {
				v.Blocks[i].Rename = f
			}
		}
		h.invalid(w, r, pageProbes, "admin/probes", v)
		return
	}
	seeOther(w, r, "/admin/probes")
}

// renameBlock changes the block name and the probe references to it. If the name is already taken,
// the probes stay with their block: settings validation finds the error and nothing is saved.
func renameBlock(s *config.Snapshot, i int, name string) {
	old := s.Blocks[i].Name
	s.Blocks[i].Name = name
	for j := range s.Probes {
		if s.Probes[j].Block == old {
			s.Probes[j].Block = name
		}
	}
}

func (h *Handler) blockDeletePage(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r)
	s := h.Config.Get()
	i := byID(s.Blocks, id, blockIDOf)
	if i < 0 {
		h.notFound(w, r)
		return
	}
	l := h.loc()
	text := l.T("It has no probes.")
	if n := len(s.ProbesByBlock()[i].Probes); n > 0 {
		text = l.T("Its probes will not be deleted: {n}. They will move to “Other probes” and keep their history.", "n", n)
	}
	h.confirm(w, r, "admin/probes", Confirm{Title: l.T("Delete block {name}?", "name", s.Blocks[i].Name), Text: text,
		Action: fmt.Sprintf("/admin/blocks/%d/delete", id), Button: l.T("Delete block"), Back: "/admin/probes"})
}

func (h *Handler) blockDelete(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r)
	_, err := h.update(r.Context(), func(s *config.Snapshot) error {
		i := byID(s.Blocks, id, blockIDOf)
		if i < 0 {
			return errNotFound
		}
		renameBlock(s, i, "")
		s.Blocks = slices.Delete(s.Blocks, i, i+1)
		return nil
	})
	if err != nil {
		h.fail(w, r, err)
		return
	}
	seeOther(w, r, "/admin/probes")
}

// probeReorder changes the order of blocks and probes. The request format is the same as for reorder:
// move=probe-12-up, move=block-3-down or order="block:probe,probe;0:probe".
func (h *Handler) probeReorder(w http.ResponseWriter, r *http.Request) {
	f, err := h.readForm(w, r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	_, err = h.update(r.Context(), func(s *config.Snapshot) error {
		if order := f.Get("order"); order != "" {
			return applyProbeOrder(s, order)
		}
		return applyProbeMove(s, f.Get("move"))
	})
	if errors.Is(err, errStale) || errors.Is(err, errNotFound) {
		v := h.probesView()
		v.Error = h.loc().T(staleOrder)
		h.invalid(w, r, pageProbes, "admin/probes", v)
		return
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	seeOther(w, r, "/admin/probes")
}

func applyProbeMove(s *config.Snapshot, move string) error {
	kind, id, d, err := parseMove(move)
	if err != nil {
		return err
	}
	switch kind {
	case "block":
		i := byID(s.Blocks, id, blockIDOf)
		if i < 0 {
			return errNotFound
		}
		if j := i + d; j >= 0 && j < len(s.Blocks) {
			s.Blocks[i], s.Blocks[j] = s.Blocks[j], s.Blocks[i]
		}
	case "probe":
		i := byID(s.Probes, id, probeIDOf)
		if i < 0 {
			return errNotFound
		}
		// The neighboring probe of the same block: probes of other blocks may stand between them in the list.
		for j := i + d; j >= 0 && j < len(s.Probes); j += d {
			if s.Probes[j].Block == s.Probes[i].Block {
				s.Probes[i], s.Probes[j] = s.Probes[j], s.Probes[i]
				break
			}
		}
	default:
		return badRequest("Invalid request")
	}
	return nil
}

// applyProbeOrder arranges the probes according to the list. As in applyOrder, the list must contain exactly
// all blocks and probes. Probes outside blocks are under number 0.
func applyProbeOrder(s *config.Snapshot, order string) error {
	parts, err := parseOrder(order)
	if err != nil {
		return err
	}
	blocks := map[int64]config.Block{0: {}}
	for _, b := range s.Blocks {
		blocks[b.ID] = b
	}
	probes := map[int64]config.Probe{}
	for _, p := range s.Probes {
		probes[p.ID] = p
	}
	var outBlocks []config.Block
	outProbes := make([]config.Probe, 0, len(s.Probes))
	for _, part := range parts {
		b, ok := blocks[part.id]
		if !ok {
			return errStale
		}
		delete(blocks, part.id)
		if part.id != 0 {
			outBlocks = append(outBlocks, b)
		}
		for _, id := range part.items {
			p, ok := probes[id]
			if !ok {
				return errStale
			}
			delete(probes, id)
			p.Block = b.Name
			outProbes = append(outProbes, p)
		}
	}
	if len(blocks) > 0 || len(probes) > 0 {
		return errStale
	}
	s.Blocks, s.Probes = outBlocks, outProbes
	return nil
}

// newBlock is the value of the block list in the probe form that means the name is in the new_block field.
const newBlock = "new"

// setBlock puts the probe in the block selected in the form and creates the block if necessary.
func setBlock(s *config.Snapshot, f *Form, p *config.Probe) {
	if !f.Values.Has("block") {
		return
	}
	switch v := f.Get("block"); v {
	case "":
		p.Block = ""
	case newBlock:
		name := f.Get("new_block")
		if name == "" {
			f.Fail("new_block", "new block", "Enter a block name")
			return
		}
		if !slices.ContainsFunc(s.Blocks, func(b config.Block) bool { return b.Name == name }) {
			s.Blocks = append(s.Blocks, config.Block{Name: name})
		}
		p.Block = name
	default:
		id, _ := strconv.ParseInt(v, 10, 64)
		i := byID(s.Blocks, id, blockIDOf)
		if i < 0 {
			f.Fail("block", "block", "This block no longer exists. Choose another one")
			return
		}
		p.Block = s.Blocks[i].Name
	}
}
