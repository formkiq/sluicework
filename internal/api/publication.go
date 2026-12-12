package api

import (
	"sluicework/internal/publication"
)

func (s *Server) publicationRoutes(route func(string, access, endpoint)) {
	ready := func() error {
		if s.Publications == nil {
			return clientError{503, "Connect the configured publication schedule owner in server setup"}
		}
		return nil
	}
	route("GET /publication-targets", member, func(r *request) (any, error) {
		if s.Publications == nil {
			return map[string]any{"configured": false, "targets": []publication.Summary{}}, nil
		}
		rows, e := s.Publications.Store.List(r.Context())
		return map[string]any{"configured": true, "owner": s.Publications.Owner, "targets": rows}, e
	})
	route("PUT /publication-targets", admin, func(r *request) (any, error) {
		if e := ready(); e != nil {
			return nil, e
		}
		var input struct {
			Target   publication.Target `json:"target"`
			Revision int64              `json:"revision"`
		}
		if e := decode(r, &input); e != nil {
			return nil, e
		}
		out, e := s.Publications.SaveTarget(r.Context(), input.Target, input.Revision)
		if e != nil {
			return nil, e
		}
		if e = s.State.Audit(r.user.Username, "publication.configure", out.Target.Key()); e != nil {
			return nil, e
		}
		return out.Summary(), nil
	})
	for _, operation := range []string{"pause", "reconcile", "refresh"} {
		permission := member
		if operation == "refresh" {
			permission = admin
		}
		route("POST /publication-targets/{id}/"+operation, permission, func(r *request) (any, error) {
			if e := ready(); e != nil {
				return nil, e
			}
			var input struct {
				Revision int64 `json:"revision"`
			}
			if e := decode(r, &input); e != nil {
				return nil, e
			}
			var e error
			switch operation {
			case "pause":
				v, err := s.Publications.Store.Get(r.Context(), oid(r))
				if err != nil {
					return nil, err
				}
				v.Target.Enabled = false
				_, e = s.Publications.SaveTarget(r.Context(), v.Target, input.Revision)
			case "refresh":
				e = s.Publications.RefreshTarget(r.Context(), oid(r), input.Revision)
			case "reconcile":
				e = s.Publications.Reconcile(r.Context(), oid(r), input.Revision)
			}
			if e != nil {
				return nil, e
			}
			if e = s.State.Audit(r.user.Username, "publication."+operation, oid(r)); e != nil {
				return nil, e
			}
			v, e := s.Publications.Store.Get(r.Context(), oid(r))
			return v.Summary(), e
		})
	}
	route("POST /publication-targets/{id}/rollback", admin, func(r *request) (any, error) {
		if e := ready(); e != nil {
			return nil, e
		}
		var input struct {
			Revision  int64  `json:"revision"`
			SourceSHA string `json:"sourceSha"`
		}
		if e := decode(r, &input); e != nil {
			return nil, e
		}
		if e := s.Publications.ReindexRollback(r.Context(), oid(r), input.Revision, input.SourceSHA); e != nil {
			return nil, e
		}
		if e := s.State.Audit(r.user.Username, "publication.rollback", oid(r)); e != nil {
			return nil, e
		}
		v, e := s.Publications.Store.Get(r.Context(), oid(r))
		return v.Summary(), e
	})
	route("POST /publication-targets/{id}/retry", admin, func(r *request) (any, error) {
		if e := ready(); e != nil {
			return nil, e
		}
		var input struct {
			Revision  int64  `json:"revision"`
			SourceSHA string `json:"sourceSha"`
		}
		if e := decode(r, &input); e != nil {
			return nil, e
		}
		if e := s.Publications.RetryRelease(r.Context(), oid(r), input.Revision, input.SourceSHA); e != nil {
			return nil, e
		}
		if e := s.State.Audit(r.user.Username, "publication.retry", oid(r)); e != nil {
			return nil, e
		}
		v, e := s.Publications.Store.Get(r.Context(), oid(r))
		return v.Summary(), e
	})
}
