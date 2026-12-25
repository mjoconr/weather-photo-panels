package web

// Primary photo labels and per-photo metadata edits on the admin Photos page.

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/mjoconr/galah/internal/store"
)

// labelChoice is one label in a dropdown.
type labelChoice struct {
	ID       int64
	Name     string
	Selected bool
}

// labelAdminRow is one label in the "Manage labels" panel.
type labelAdminRow struct {
	ID          int64
	Name        string
	BirthDate   string
	ShowOnFrame bool
	Photos      int
	Example     string // how the label reads today, e.g. "Sam aged 6 weeks"
}

type metaEditJSON struct {
	OK                bool        `json:"ok"`
	Error             string      `json:"error,omitempty"`
	ID                string      `json:"id"`
	LabelID           int64       `json:"label_id"`
	Description       string      `json:"description"`
	DescriptionEdited bool        `json:"description_edited"`
	OriginalCaption   string      `json:"original_caption"`
	Sender            string      `json:"sender"`
	SenderOverridden  bool        `json:"sender_overridden"`
	OriginalSender    string      `json:"original_sender"`
	TakenDate         string      `json:"taken_date"`
	When              string      `json:"when"`
	Forwarded         bool        `json:"forwarded"`
	FrameCaption      string      `json:"frame_caption"`
	FrameSender       string      `json:"frame_sender"`
	LabelText         string      `json:"label_text"`
	Labels            []labelJSON `json:"labels"`
}

type labelJSON struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	BirthDate   string `json:"birth_date"`
	ShowOnFrame bool   `json:"show_on_frame"`
}

func (s *Server) metaJSON(r *http.Request, id string) (metaEditJSON, int) {
	ctx := r.Context()
	m, err := s.Store.PhotoMetaOf(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return metaEditJSON{Error: "not found"}, http.StatusNotFound
		}
		s.Logf("photo meta: %v", err)
		return metaEditJSON{Error: "internal"}, http.StatusInternalServerError
	}
	out := metaEditJSON{
		OK: true, ID: id, LabelID: m.LabelID,
		Description: m.EffectiveDescription(), DescriptionEdited: m.DescriptionSet, OriginalCaption: m.OrigCaption,
		Sender: m.EffectiveSender(), SenderOverridden: m.SenderSet, OriginalSender: m.OrigSender,
		TakenDate:    m.TakenAt.In(s.loc).Format("2006-01-02"),
		When:         m.TakenAt.In(s.loc).Format("2 Jan 2006 3:04 PM"),
		Forwarded:    m.Forwarded,
		FrameCaption: m.FrameCaption(s.loc), FrameSender: m.EffectiveSender(),
		Labels: []labelJSON{},
	}
	if m.Label != nil {
		out.LabelText = store.LabelAgeText(m.Label.Name, m.Label.BirthDate, m.TakenAt, s.loc)
	}
	labels, _ := s.Store.ListPhotoLabels(ctx)
	for _, l := range labels {
		out.Labels = append(out.Labels, labelJSON{ID: l.ID, Name: l.Name, BirthDate: l.BirthDate, ShowOnFrame: l.ShowOnFrame})
	}
	return out, http.StatusOK
}

// adminPhotoMeta returns one photo's editable metadata (GET) or saves it (POST).
func (s *Server) adminPhotoMeta(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !idRe.MatchString(id) {
		writeJSON(w, http.StatusNotFound, metaEditJSON{Error: "not found"})
		return
	}
	if r.Method == http.MethodGet {
		out, code := s.metaJSON(r, id)
		writeJSON(w, code, out)
		return
	}
	_ = r.ParseForm()
	back := viewPath(r.PostForm.Get("view"))
	fail := func(code int, msg string) {
		if wantsJSON(r) {
			writeJSON(w, code, metaEditJSON{Error: msg})
			return
		}
		redirectTo(w, r, back, msg, "")
	}
	var e store.PhotoEdit
	if v, ok := r.PostForm["label_id"]; ok {
		var id64 int64
		if s := strings.TrimSpace(v[0]); s != "" {
			n, err := strconv.ParseInt(s, 10, 64)
			if err != nil || n < 0 {
				fail(http.StatusBadRequest, "Choose a label from the list.")
				return
			}
			id64 = n
		}
		e.LabelID = &id64
	}
	if v, ok := r.PostForm["description"]; ok {
		d := v[0]
		e.Description = &d
	}
	if v, ok := r.PostForm["sender"]; ok {
		snd := v[0]
		e.Sender = &snd
	}
	e.TakenDate = r.PostForm.Get("taken_date")
	if err := s.Store.EditPhotoMeta(r.Context(), id, e, s.loc); err != nil {
		var bad store.ErrBadInput
		switch {
		case errors.Is(err, store.ErrNotFound):
			fail(http.StatusNotFound, "No such photo.")
		case errors.As(err, &bad):
			fail(http.StatusBadRequest, bad.Error())
		default:
			s.Logf("photo meta save: %v", err)
			fail(http.StatusInternalServerError, "Could not save.")
		}
		return
	}
	if r.PostForm.Get("reset_description") == "1" {
		if err := s.Store.ResetPhotoDescription(r.Context(), id); err != nil {
			s.Logf("photo meta reset: %v", err)
		}
	}
	if wantsJSON(r) {
		out, code := s.metaJSON(r, id)
		writeJSON(w, code, out)
		return
	}
	redirectTo(w, r, back, "Photo details saved.", "p-"+id)
}

func labelError(err error) string {
	var bad store.ErrBadInput
	switch {
	case errors.Is(err, store.ErrLabelExists):
		return "A label with that name already exists."
	case errors.As(err, &bad):
		return bad.Error()
	case errors.Is(err, store.ErrNotFound):
		return "No such label."
	}
	return "Could not save the label."
}

func formLabelID(r *http.Request) (int64, bool) {
	n, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return n, err == nil && n > 0
}

func (s *Server) adminLabelCreate(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	_, err := s.Store.CreatePhotoLabel(r.Context(), r.PostForm.Get("name"), r.PostForm.Get("birth_date"), r.PostForm.Get("show_on_frame") == "1")
	if err != nil {
		redirectTo(w, r, pathPhotos, labelError(err), "labels")
		return
	}
	redirectTo(w, r, pathPhotos, "Label added.", "labels")
}

func (s *Server) adminLabelUpdate(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	id, ok := formLabelID(r)
	if !ok {
		redirectTo(w, r, pathPhotos, "No such label.", "labels")
		return
	}
	err := s.Store.UpdatePhotoLabel(r.Context(), id, r.PostForm.Get("name"), r.PostForm.Get("birth_date"), r.PostForm.Get("show_on_frame") == "1")
	if err != nil {
		if !errors.Is(err, store.ErrLabelExists) && !errors.Is(err, store.ErrNotFound) {
			var bad store.ErrBadInput
			if !errors.As(err, &bad) {
				s.Logf("label update: %v", err)
			}
		}
		redirectTo(w, r, pathPhotos, labelError(err), "labels")
		return
	}
	redirectTo(w, r, pathPhotos, "Label saved.", "labels")
}

func (s *Server) adminLabelDelete(w http.ResponseWriter, r *http.Request) {
	id, ok := formLabelID(r)
	if !ok {
		redirectTo(w, r, pathPhotos, "No such label.", "labels")
		return
	}
	if err := s.Store.DeletePhotoLabel(r.Context(), id); err != nil {
		redirectTo(w, r, pathPhotos, labelError(err), "labels")
		return
	}
	redirectTo(w, r, pathPhotos, "Label deleted. Photos that had it no longer carry a label.", "labels")
}
