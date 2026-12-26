// Package api expõe o Entregador por HTTP.
package api

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/leonardo-turque/entregador/assinatura"
	"github.com/leonardo-turque/entregador/internal/banco"
	"github.com/leonardo-turque/entregador/internal/cofre"
	"github.com/leonardo-turque/entregador/internal/motor"
	"github.com/leonardo-turque/entregador/internal/rede"
)

const (
	corpoMaximo = 256 << 10
	convivencia = 24 * time.Hour // o segredo antigo ainda vale depois da troca
)

//go:embed painel
var painel embed.FS

var (
	tipoValido   = regexp.MustCompile(`^[a-z0-9_]+(\.[a-z0-9_]+)*$`)
	filtroValido = regexp.MustCompile(`^[a-z0-9_]+(\.[a-z0-9_]+)*(\.\*)?$`)
)

type API struct {
	Banco       *banco.Banco
	Cofre       *cofre.Cofre
	Motor       *motor.Motor
	Chave       string
	RedeInterna bool
}

type erroHTTP struct {
	codigo int
	texto  string
}

func (e erroHTTP) Error() string { return e.texto }

func invalido(texto string) error { return erroHTTP{http.StatusBadRequest, texto} }

func (a *API) Rotas() http.Handler {
	mux := http.NewServeMux()
	rota := func(padrao string, f func(http.ResponseWriter, *http.Request) (int, any, error)) {
		mux.HandleFunc(padrao, func(w http.ResponseWriter, r *http.Request) {
			if !a.autorizado(r) {
				responder(w, http.StatusUnauthorized, map[string]string{"erro": "Envie a chave em Authorization: Bearer <chave>."})
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, corpoMaximo)
			codigo, corpo, err := f(w, r)
			if err != nil {
				codigo, corpo = traduzir(r, err)
			}
			responder(w, codigo, corpo)
		})
	}
	rota("POST /v1/eventos", a.criarEvento)
	rota("POST /v1/destinos", a.criarDestino)
	rota("GET /v1/destinos", a.listarDestinos)
	rota("PATCH /v1/destinos/{id}", a.alterarDestino)
	rota("DELETE /v1/destinos/{id}", a.apagarDestino)
	rota("POST /v1/destinos/{id}/segredo", a.trocarSegredo)
	rota("GET /v1/entregas", a.listarEntregas)
	rota("GET /v1/entregas/{id}", a.verEntrega)
	rota("POST /v1/entregas/{id}/repetir", a.repetir)
	rota("GET /v1/resumo", func(_ http.ResponseWriter, r *http.Request) (int, any, error) {
		s, err := a.Banco.Resumo(r.Context())
		return http.StatusOK, s, err
	})
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		if !a.autorizado(r) {
			http.Error(w, "não autorizado", http.StatusUnauthorized)
			return
		}
		s, err := a.Banco.Resumo(r.Context())
		if err != nil {
			http.Error(w, "banco indisponível", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		a.Motor.Medidas.Escrever(w, s)
	})
	mux.HandleFunc("GET /saude", func(w http.ResponseWriter, r *http.Request) {
		if err := a.Banco.Responde(r.Context()); err != nil {
			http.Error(w, "banco indisponível", http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte("ok\n"))
	})
	arquivos, _ := fs.Sub(painel, "painel")
	servir := http.FileServerFS(arquivos)
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src data:; frame-ancestors 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-cache")
		servir.ServeHTTP(w, r)
	})
	return mux
}

func (a *API) autorizado(r *http.Request) bool {
	recebida, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	// Comparar os resumos, e não as chaves, evita que o tempo de resposta revele o tamanho ou o começo da chave.
	x, y := sha256.Sum256([]byte(recebida)), sha256.Sum256([]byte(a.Chave))
	return ok && subtle.ConstantTimeCompare(x[:], y[:]) == 1
}

func (a *API) criarEvento(_ http.ResponseWriter, r *http.Request) (int, any, error) {
	var p struct {
		Tipo  string          `json:"tipo"`
		Dados json.RawMessage `json:"dados"`
	}
	if err := ler(r, &p); err != nil {
		return 0, nil, err
	}
	if len(p.Tipo) > 100 || !tipoValido.MatchString(p.Tipo) {
		return 0, nil, invalido(`"tipo" deve ser como pagamento.aprovado: letras minúsculas, números, _ e pontos.`)
	}
	if len(p.Dados) == 0 {
		return 0, nil, invalido(`"dados" é obrigatório.`)
	}
	chave := r.Header.Get("Idempotency-Key")
	if len(chave) > 200 {
		return 0, nil, invalido("Idempotency-Key deve ter até 200 caracteres.")
	}
	var dados bytes.Buffer
	if err := json.Compact(&dados, p.Dados); err != nil {
		return 0, nil, invalido("JSON inválido.")
	}
	corpo, err := json.Marshal(struct {
		Tipo    string          `json:"type"`
		Horario time.Time       `json:"timestamp"`
		Dados   json.RawMessage `json:"data"`
	}{p.Tipo, time.Now().UTC().Truncate(time.Millisecond), dados.Bytes()})
	if err != nil {
		return 0, nil, err
	}
	resumo := sha256.Sum256(append([]byte(p.Tipo+"\n"), dados.Bytes()...))
	e, err := a.Banco.CriarEvento(r.Context(), cofre.NovoID("msg"), p.Tipo, corpo, chave, resumo[:])
	a.Motor.Acordar()
	return http.StatusAccepted, e, err
}

type destinoComSegredo struct {
	banco.Destino
	Segredo string `json:"segredo"`
}

func (a *API) criarDestino(_ http.ResponseWriter, r *http.Request) (int, any, error) {
	var p struct {
		URL       string   `json:"url"`
		Descricao string   `json:"descricao"`
		Eventos   []string `json:"eventos"`
	}
	if err := ler(r, &p); err != nil {
		return 0, nil, err
	}
	if err := a.conferirDestino(&p.URL, &p.Descricao, &p.Eventos); err != nil {
		return 0, nil, err
	}
	id, segredo := cofre.NovoID("dst"), assinatura.NovoSegredo()
	d, err := a.Banco.CriarDestino(r.Context(), id, p.URL, p.Descricao, p.Eventos, a.Cofre.Fechar(id, segredo))
	return http.StatusCreated, destinoComSegredo{d, segredo.Texto()}, err
}

func (a *API) conferirDestino(url, descricao *string, eventos *[]string) error {
	if url != nil {
		if len(*url) > 2000 {
			return invalido("Endereço longo demais.")
		}
		if err := rede.ValidarURL(*url, a.RedeInterna); err != nil {
			return invalido("url: " + err.Error() + ".")
		}
	}
	if descricao != nil && len(*descricao) > 200 {
		return invalido("A descrição deve ter até 200 caracteres.")
	}
	if eventos != nil {
		if *eventos == nil {
			*eventos = []string{}
		}
		if len(*eventos) > 50 {
			return invalido("Use até 50 tipos de evento.")
		}
		for _, e := range *eventos {
			if len(e) > 100 || !filtroValido.MatchString(e) {
				return invalido(`eventos: use tipos como pagamento.aprovado ou pagamento.*`)
			}
		}
	}
	return nil
}

func (a *API) listarDestinos(_ http.ResponseWriter, r *http.Request) (int, any, error) {
	d, err := a.Banco.Destinos(r.Context())
	return http.StatusOK, map[string]any{"itens": d}, err
}

func (a *API) alterarDestino(_ http.ResponseWriter, r *http.Request) (int, any, error) {
	var p struct {
		URL       *string   `json:"url"`
		Descricao *string   `json:"descricao"`
		Eventos   *[]string `json:"eventos"`
		Ativo     *bool     `json:"ativo"`
	}
	if err := ler(r, &p); err != nil {
		return 0, nil, err
	}
	if err := a.conferirDestino(p.URL, p.Descricao, p.Eventos); err != nil {
		return 0, nil, err
	}
	d, err := a.Banco.AlterarDestino(r.Context(), r.PathValue("id"), p.URL, p.Descricao, p.Eventos, p.Ativo)
	a.Motor.Acordar()
	return http.StatusOK, d, err
}

func (a *API) apagarDestino(_ http.ResponseWriter, r *http.Request) (int, any, error) {
	return http.StatusNoContent, nil, a.Banco.ApagarDestino(r.Context(), r.PathValue("id"))
}

func (a *API) trocarSegredo(_ http.ResponseWriter, r *http.Request) (int, any, error) {
	id, segredo := r.PathValue("id"), assinatura.NovoSegredo()
	err := a.Banco.TrocarSegredo(r.Context(), id, a.Cofre.Fechar(id, segredo), convivencia)
	return http.StatusOK, map[string]any{"segredo": segredo.Texto(), "anteriorValeAte": time.Now().Add(convivencia).UTC()}, err
}

func (a *API) listarEntregas(_ http.ResponseWriter, r *http.Request) (int, any, error) {
	q := r.URL.Query()
	f := banco.FiltroEntregas{Estado: q.Get("estado"), Destino: q.Get("destino"), Limite: 30}
	switch f.Estado {
	case "", "pendente", "entregue", "desistiu":
	default:
		return 0, nil, invalido("estado deve ser pendente, entregue ou desistiu.")
	}
	if s := q.Get("antes"); s != "" {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < 1 {
			return 0, nil, invalido("antes deve ser o id de uma entrega.")
		}
		f.Antes = n
	}
	e, err := a.Banco.Entregas(r.Context(), f)
	return http.StatusOK, map[string]any{"itens": e}, err
}

func (a *API) verEntrega(_ http.ResponseWriter, r *http.Request) (int, any, error) {
	id, err := idEntrega(r)
	if err != nil {
		return 0, nil, err
	}
	e, err := a.Banco.Entregas(r.Context(), banco.FiltroEntregas{ID: id, Limite: 1})
	if err == nil && len(e) == 0 {
		err = banco.ErrNaoEncontrado
	}
	if err != nil {
		return 0, nil, err
	}
	return http.StatusOK, e[0], nil
}

func (a *API) repetir(_ http.ResponseWriter, r *http.Request) (int, any, error) {
	id, err := idEntrega(r)
	if err != nil {
		return 0, nil, err
	}
	err = a.Banco.Repetir(r.Context(), id)
	a.Motor.Acordar()
	return http.StatusAccepted, map[string]string{"estado": "pendente"}, err
}

func idEntrega(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		return 0, banco.ErrNaoEncontrado
	}
	return id, nil
}

func ler(r *http.Request, destino any) error {
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields() // "evento" no lugar de "eventos" deve dar erro, não ser ignorado
	err := d.Decode(destino)
	var grande *http.MaxBytesError
	if errors.As(err, &grande) {
		return erroHTTP{http.StatusRequestEntityTooLarge, "O pedido passa de 256 KB. Envie só o id e deixe o destino buscar o resto."}
	}
	if err != nil || d.More() {
		return invalido("JSON inválido ou com campo desconhecido.")
	}
	return nil
}

func traduzir(r *http.Request, err error) (int, any) {
	codigo, texto := http.StatusInternalServerError, "Erro interno. Tente de novo em instantes."
	var h erroHTTP
	var pg *pgconn.PgError
	switch {
	case errors.As(err, &h):
		codigo, texto = h.codigo, h.texto
	case errors.Is(err, banco.ErrNaoEncontrado):
		codigo, texto = http.StatusNotFound, "Não encontrado."
	case errors.Is(err, banco.ErrChaveReusada), errors.Is(err, banco.ErrEmAndamento):
		codigo, texto = http.StatusConflict, strings.ToUpper(err.Error()[:1])+err.Error()[1:]+"."
	case errors.As(err, &pg) && pg.Code == "22021": // byte nulo ou texto que não é UTF-8
		codigo, texto = http.StatusBadRequest, "O pedido tem caracteres inválidos."
	default:
		slog.Error("pedido falhou", "rota", r.Pattern, "erro", err)
	}
	return codigo, map[string]string{"erro": texto}
}

func responder(w http.ResponseWriter, codigo int, corpo any) {
	w.Header().Set("Cache-Control", "no-store")
	if corpo == nil {
		w.WriteHeader(codigo)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(codigo)
	json.NewEncoder(w).Encode(corpo)
}
