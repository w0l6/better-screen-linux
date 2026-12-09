package server

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/w0l6/better-screen-linux/internal/store"
	"github.com/w0l6/better-screen-linux/internal/supervisor"
)

type wsStatus struct {
	Type     string     `json:"type"`
	State    string     `json:"state"`
	PID      int        `json:"pid,omitempty"`
	Started  *time.Time `json:"started_at,omitempty"`
	ExitCode *int       `json:"exit_code,omitempty"`
	Level    int        `json:"level"`
}

// handleWS relie un navigateur au terminal d'une session.
//
// Serveur → navigateur : trames binaires = sortie du terminal ; trames texte
// JSON = {"type":"status"|"reset"|"error", ...}. Après "reset", la trame
// binaire suivante est l'historique complet à réafficher.
//
// Navigateur → serveur : trames binaires = frappes clavier (ignorées sans le
// droit d'écrire) ; texte JSON {"type":"resize","cols":N,"rows":N}.
func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	x, lvl, ok := s.loadSession(w, r, store.LevelRead)
	if !ok {
		return
	}
	u := currentUser(r)
	c, err := websocket.Accept(w, r, nil) // refuse les origines étrangères
	if err != nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(1 << 20)

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	var level atomic.Int32
	level.Store(int32(lvl))

	sub, backlog := s.sup.Subscribe(x.ID)
	defer s.sup.Unsubscribe(x.ID, sub)

	sendStatus := func() error {
		cur, err := s.st.SessionByID(x.ID)
		if err != nil {
			return err
		}
		b, _ := json.Marshal(wsStatus{Type: "status", State: cur.State, PID: cur.PID, Started: cur.StartedAt, ExitCode: cur.ExitCode, Level: int(level.Load())})
		return c.Write(ctx, websocket.MessageText, b)
	}
	if sendStatus() != nil {
		return
	}
	if c.Write(ctx, websocket.MessageBinary, backlog) != nil {
		return
	}

	// Lecture : clavier et redimensionnement.
	go func() {
		defer cancel()
		for {
			typ, data, err := c.Read(ctx)
			if err != nil {
				return
			}
			if level.Load() < store.LevelWrite {
				continue
			}
			switch typ {
			case websocket.MessageBinary:
				_ = s.sup.Input(x.ID, data)
			case websocket.MessageText:
				var m struct {
					Type string `json:"type"`
					Cols int    `json:"cols"`
					Rows int    `json:"rows"`
				}
				if json.Unmarshal(data, &m) == nil && m.Type == "resize" && m.Cols > 0 && m.Rows > 0 {
					_ = s.sup.Resize(x.ID, m.Cols, m.Rows)
				}
			}
		}
	}()

	recheck := time.NewTicker(2 * time.Second)
	defer recheck.Stop()
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case msg, open := <-sub.C:
			if !open {
				// Abonnement coupé (client trop lent ou session supprimée) :
				// le navigateur se reconnectera.
				c.Close(websocket.StatusTryAgainLater, "reconnexion nécessaire")
				return
			}
			var err error
			switch msg.Kind {
			case supervisor.KindOutput:
				err = c.Write(ctx, websocket.MessageBinary, msg.Data)
			case supervisor.KindReset:
				if err = c.Write(ctx, websocket.MessageText, []byte(`{"type":"reset"}`)); err == nil {
					err = c.Write(ctx, websocket.MessageBinary, msg.Data)
				}
			case supervisor.KindStatus:
				err = sendStatus()
			}
			if err != nil {
				return
			}
		case <-recheck.C:
			// Les droits peuvent changer pendant que le terminal est ouvert.
			fresh, err := s.st.UserByID(u.ID)
			if err != nil {
				c.Close(websocket.StatusPolicyViolation, "compte supprimé")
				return
			}
			now := int32(s.st.Level(fresh, x.ID))
			if now < store.LevelRead {
				c.Close(websocket.StatusPolicyViolation, "accès retiré")
				return
			}
			if level.Swap(now) != now && sendStatus() != nil {
				return
			}
		case <-ping.C:
			pctx, pcancel := context.WithTimeout(ctx, 10*time.Second)
			err := c.Ping(pctx)
			pcancel()
			if err != nil {
				return
			}
		}
	}
}
