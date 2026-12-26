// Package testes exercita o Entregador inteiro: Postgres e servidores HTTP de verdade, nada simulado por dentro.
package testes

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/leonardo-turque/entregador/internal/api"
	"github.com/leonardo-turque/entregador/internal/banco"
	"github.com/leonardo-turque/entregador/internal/cofre"
	"github.com/leonardo-turque/entregador/internal/motor"
)

const (
	chaveAPI    = "chave-dos-testes-123"
	chaveMestra = "MDEyMzQ1Njc4OTAxMjM0NTY3ODkwMTIzNDU2Nzg5MDE="
)

// novoBanco cria um banco só para o teste, para que todos rodem ao mesmo tempo sem se misturar.
func novoBanco(t testing.TB) string {
	t.Helper()
	base := os.Getenv("TESTE_BANCO_URL")
	if base == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("defina TESTE_BANCO_URL")
		}
		t.Skip("defina TESTE_BANCO_URL para rodar (veja o README)")
	}
	ctx := context.Background()
	c, err := pgx.Connect(ctx, base)
	certo(t, err)
	defer c.Close(ctx)
	nome := strings.ToLower(cofre.NovoID("t"))
	_, err = c.Exec(ctx, "create database "+nome)
	certo(t, err)
	t.Cleanup(func() {
		if c, err := pgx.Connect(ctx, base); err == nil {
			defer c.Close(ctx)
			c.Exec(ctx, "drop database "+nome+" with (force)")
		}
	})
	u, err := url.Parse(base)
	certo(t, err)
	u.Path = "/" + nome
	return u.String()
}

type bancada struct {
	t     testing.TB
	url   string
	banco *banco.Banco
	parar func() // desliga o motor e espera ele terminar
}

func configPadrao() motor.Config {
	ms := time.Millisecond
	return motor.Config{Simultaneas: 64, PorDestino: 8, Esperas: []time.Duration{20 * ms, 20 * ms, 20 * ms}, TempoLimite: 2 * time.Second,
		Reserva: 10 * time.Second, Tolerancia: time.Hour, Sondagem: 10 * ms, RedeInterna: true}
}

func montar(t testing.TB, mudar ...func(*motor.Config)) *bancada {
	t.Helper()
	cfg := configPadrao()
	for _, f := range mudar {
		f(&cfg)
	}
	b, err := banco.Abrir(context.Background(), novoBanco(t))
	certo(t, err)
	t.Cleanup(b.Fechar)
	c, err := cofre.Novo(chaveMestra)
	certo(t, err)
	m := motor.Novo(b, c, cfg)
	ctx, cancelar := context.WithCancel(context.Background())
	fim := make(chan struct{})
	go func() { defer close(fim); m.Rodar(ctx) }()
	s := httptest.NewServer((&api.API{Banco: b, Cofre: c, Motor: m, Chave: chaveAPI, RedeInterna: cfg.RedeInterna}).Rotas())
	parar := func() { cancelar(); <-fim }
	t.Cleanup(func() { parar(); s.Close() })
	return &bancada{t, s.URL, b, parar}
}

func certo(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type objeto = map[string]any

func pedir(base, metodo, caminho string, corpo any, cabecalhos ...string) (int, objeto, error) {
	var b []byte
	if s, ok := corpo.(string); ok {
		b = []byte(s)
	} else if corpo != nil {
		b, _ = json.Marshal(corpo)
	}
	r, err := http.NewRequest(metodo, base+caminho, bytes.NewReader(b))
	if err != nil {
		return 0, nil, err
	}
	r.Header.Set("Authorization", "Bearer "+chaveAPI)
	for i := 0; i < len(cabecalhos); i += 2 {
		r.Header.Set(cabecalhos[i], cabecalhos[i+1])
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	o := objeto{}
	json.NewDecoder(resp.Body).Decode(&o)
	return resp.StatusCode, o, nil
}

func (b *bancada) pedir(quer int, metodo, caminho string, corpo any, cabecalhos ...string) objeto {
	b.t.Helper()
	codigo, o, err := pedir(b.url, metodo, caminho, corpo, cabecalhos...)
	certo(b.t, err)
	if codigo != quer {
		b.t.Fatalf("%s %s: %d %v, esperado %d", metodo, caminho, codigo, o, quer)
	}
	return o
}

func (b *bancada) destino(url string, eventos ...string) (id, segredo string) {
	b.t.Helper()
	d := b.pedir(201, "POST", "/v1/destinos", objeto{"url": url, "eventos": eventos})
	return d["id"].(string), d["segredo"].(string)
}

func (b *bancada) evento(tipo string, dados any) string {
	b.t.Helper()
	return b.pedir(202, "POST", "/v1/eventos", objeto{"tipo": tipo, "dados": dados})["id"].(string)
}

func (b *bancada) entregas(filtro string) (l []objeto) {
	b.t.Helper()
	for _, i := range b.pedir(200, "GET", "/v1/entregas?"+filtro, nil)["itens"].([]any) {
		l = append(l, i.(objeto))
	}
	return
}

func (b *bancada) esperarEstado(estado string, quantas int) []objeto {
	b.t.Helper()
	var l []objeto
	ate(b.t, fmt.Sprintf("%d entregas em %q", quantas, estado), func() bool { l = b.entregas("estado=" + estado); return len(l) == quantas })
	return l
}

func ate(t testing.TB, oque string, f func() bool) {
	t.Helper()
	for fim := time.Now().Add(10 * time.Second); time.Now().Before(fim); time.Sleep(10 * time.Millisecond) {
		if f() {
			return
		}
	}
	t.Fatalf("não aconteceu a tempo: %s", oque)
}

type recebido struct {
	caminho   string
	cabecalho http.Header
	corpo     []byte
	em        time.Time
}

// destinoReal é um servidor HTTP que guarda o que recebe. responder recebe o número do pedido, a partir de 1.
type destinoReal struct {
	*httptest.Server
	mu    sync.Mutex
	lista []recebido
}

func novoDestino(t testing.TB, responder func(n int, w http.ResponseWriter)) *destinoReal {
	d := &destinoReal{}
	d.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		corpo, _ := io.ReadAll(r.Body)
		d.mu.Lock()
		d.lista = append(d.lista, recebido{r.URL.Path, r.Header.Clone(), corpo, time.Now()})
		n := len(d.lista)
		d.mu.Unlock()
		if responder != nil {
			responder(n, w)
		}
	}))
	t.Cleanup(d.Close)
	return d
}

func (d *destinoReal) recebidos() []recebido {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]recebido(nil), d.lista...)
}
