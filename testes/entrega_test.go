package testes

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/leonardo-turque/entregador/assinatura"
	"github.com/leonardo-turque/entregador/internal/motor"
)

func confere(t *testing.T, r recebido, segredo string) error {
	t.Helper()
	s, err := assinatura.LerSegredo(segredo)
	certo(t, err)
	return assinatura.Conferir(r.cabecalho, r.corpo, s, time.Now())
}

func TestEntregaAssinada(t *testing.T) {
	t.Parallel()
	b, d := montar(t), novoDestino(t, nil)
	_, segredo := b.destino(d.URL + "/avisos")
	id := b.evento("pagamento.aprovado", json.RawMessage(`{"pedido": 12345678901234567890, "nome": "João <3"}`))
	e := b.esperarEstado("entregue", 1)[0]
	r := d.recebidos()[0]
	certo(t, confere(t, r, segredo))
	if r.cabecalho.Get("webhook-id") != id || e["evento"] != id || r.caminho != "/avisos" {
		t.Errorf("id ou caminho errado: %v %v", r.cabecalho, r.caminho)
	}
	var corpo struct {
		Type      string
		Timestamp time.Time
		Data      struct {
			Pedido json.Number
			Nome   string
		}
	}
	certo(t, json.Unmarshal(r.corpo, &corpo))
	if corpo.Type != "pagamento.aprovado" || corpo.Data.Pedido != "12345678901234567890" || corpo.Data.Nome != "João <3" || time.Since(corpo.Timestamp) > time.Minute {
		t.Errorf("corpo errado: %s", r.corpo)
	}
}

func TestTentaDeNovoComOMesmoAviso(t *testing.T) {
	t.Parallel()
	b := montar(t)
	d := novoDestino(t, func(n int, w http.ResponseWriter) {
		if n < 3 {
			http.Error(w, "banco fora \x00\xff", 503)
		}
	})
	_, segredo := b.destino(d.URL)
	b.evento("a", 1)
	e := b.esperarEstado("entregue", 1)[0]
	rs, ts := d.recebidos(), e["tentativas"].([]any)
	if len(rs) != 3 || len(ts) != 3 {
		t.Fatalf("%d pedidos e %d tentativas registradas, esperado 3", len(rs), len(ts))
	}
	for _, r := range rs {
		certo(t, confere(t, r, segredo))
		if r.cabecalho.Get("webhook-id") != rs[0].cabecalho.Get("webhook-id") || !bytes.Equal(r.corpo, rs[0].corpo) {
			t.Error("a nova tentativa mudou o id ou o corpo; o destino não reconheceria o repetido")
		}
	}
	if p := ts[0].(objeto); p["codigo"] != 503.0 || p["resposta"] != "banco fora \n" {
		t.Errorf("primeira tentativa registrada como %v", p)
	}
}

func TestDesisteERepeteAPedido(t *testing.T) {
	t.Parallel()
	b := montar(t)
	var consertado atomic.Bool
	d := novoDestino(t, func(_ int, w http.ResponseWriter) {
		if !consertado.Load() {
			w.WriteHeader(500)
		}
	})
	b.destino(d.URL)
	b.evento("a", 1)
	e := b.esperarEstado("desistiu", 1)[0]
	if n := len(d.recebidos()); n != 4 {
		t.Errorf("%d tentativas, esperado 1 + 3 novas", n)
	}
	repetir := fmt.Sprintf("/v1/entregas/%.0f/repetir", e["id"])
	b.pedir(202, "POST", repetir, nil)
	ate(t, "novo ciclo completo", func() bool { return len(d.recebidos()) == 8 })
	b.esperarEstado("desistiu", 1)
	consertado.Store(true)
	b.pedir(202, "POST", repetir, nil)
	if n := len(b.esperarEstado("entregue", 1)[0]["tentativas"].([]any)); n != 9 {
		t.Errorf("histórico com %d tentativas, esperado 9", n)
	}
}

func TestDestinoQueNaoQuerMaisEPausado(t *testing.T) {
	t.Parallel()
	b := montar(t)
	var aceita atomic.Bool
	d := novoDestino(t, func(_ int, w http.ResponseWriter) {
		if !aceita.Load() {
			w.WriteHeader(http.StatusGone)
		}
	})
	id, _ := b.destino(d.URL)
	b.evento("a", 1)
	b.esperarEstado("desistiu", 1)
	b.evento("a", 2)
	time.Sleep(200 * time.Millisecond)
	if n := len(d.recebidos()); n != 1 {
		t.Fatalf("destino pausado recebeu %d avisos", n)
	}
	if e := b.entregas("estado=pendente"); len(e) != 1 || e[0]["destinoAtivo"] != false {
		t.Errorf("o aviso deveria estar guardado: %v", e)
	}
	aceita.Store(true)
	b.pedir(200, "PATCH", "/v1/destinos/"+id, objeto{"ativo": true})
	b.esperarEstado("entregue", 1)
}

func TestDestinoFalhandoHaMuitoTempoEPausado(t *testing.T) {
	t.Parallel()
	b := montar(t, func(c *motor.Config) {
		c.Tolerancia = 100 * time.Millisecond
		c.Esperas = []time.Duration{60 * time.Millisecond, 60 * time.Millisecond, 60 * time.Millisecond, time.Hour}
	})
	d := novoDestino(t, func(_ int, w http.ResponseWriter) { w.WriteHeader(500) })
	b.destino(d.URL)
	b.evento("a", 1)
	ate(t, "destino pausado", func() bool {
		d := b.pedir(200, "GET", "/v1/destinos", nil)["itens"].([]any)[0].(objeto)
		return d["ativo"] == false && strings.Contains(d["motivoPausa"].(string), "falham")
	})
}

func TestRespeitaRetryAfter(t *testing.T) {
	t.Parallel()
	b := montar(t)
	d := novoDestino(t, func(n int, w http.ResponseWriter) {
		if n == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(429)
		}
	})
	b.destino(d.URL)
	b.evento("a", 1)
	b.esperarEstado("entregue", 1)
	if r := d.recebidos(); r[1].em.Sub(r[0].em) < 950*time.Millisecond {
		t.Errorf("voltou depois de %s, o destino pediu 1s", r[1].em.Sub(r[0].em))
	}
}

func TestNaoSegueRedirecionamento(t *testing.T) {
	t.Parallel()
	b, alvo := montar(t), novoDestino(t, nil)
	d := novoDestino(t, func(_ int, w http.ResponseWriter) { w.Header().Set("Location", alvo.URL); w.WriteHeader(307) })
	b.destino(d.URL)
	b.evento("a", 1)
	b.esperarEstado("desistiu", 1)
	if len(alvo.recebidos()) != 0 {
		t.Error("seguiu o redirecionamento")
	}
}

func TestIdempotencia(t *testing.T) {
	t.Parallel()
	b, d := montar(t), novoDestino(t, nil)
	b.destino(d.URL)
	var ids sync.Map
	var g sync.WaitGroup
	for range 20 {
		g.Go(func() {
			codigo, o, err := pedir(b.url, "POST", "/v1/eventos", objeto{"tipo": "a", "dados": 1}, "Idempotency-Key", "pedido-1")
			if err != nil || codigo != 202 {
				t.Errorf("%d %v %v", codigo, o, err)
				return
			}
			ids.Store(o["id"], true)
		})
	}
	g.Wait()
	n := 0
	ids.Range(func(any, any) bool { n++; return true })
	if n != 1 {
		t.Errorf("20 pedidos iguais criaram %d eventos", n)
	}
	b.pedir(409, "POST", "/v1/eventos", objeto{"tipo": "a", "dados": 2}, "Idempotency-Key", "pedido-1")
	b.esperarEstado("entregue", 1)
	if n := len(d.recebidos()); n != 1 {
		t.Errorf("destino recebeu %d vezes", n)
	}
}

func TestCadaDestinoRecebeOQuePediu(t *testing.T) {
	t.Parallel()
	b, d := montar(t), novoDestino(t, nil)
	b.destino(d.URL + "/tudo")
	b.destino(d.URL+"/exato", "pagamento.aprovado")
	b.destino(d.URL+"/familia", "pagamento.*")
	for _, tipo := range []string{"pagamento.aprovado", "pagamento.recusado", "pagamentos.x", "conta.criada"} {
		b.evento(tipo, tipo)
	}
	b.esperarEstado("entregue", 7)
	total := map[string]int{}
	for _, r := range d.recebidos() {
		total[r.caminho]++
	}
	if fmt.Sprint(total) != "map[/exato:1 /familia:2 /tudo:4]" {
		t.Error(total)
	}
}

func TestDestinoTravadoNaoSeguraOsOutros(t *testing.T) {
	t.Parallel()
	b := montar(t, func(c *motor.Config) { c.Simultaneas, c.PorDestino, c.TempoLimite = 12, 4, 3*time.Second })
	var agora, maximo atomic.Int32
	travado := novoDestino(t, func(_ int, _ http.ResponseWriter) {
		n := agora.Add(1)
		for m := maximo.Load(); n > m && !maximo.CompareAndSwap(m, n); m = maximo.Load() {
		}
		time.Sleep(2 * time.Second)
		agora.Add(-1)
	})
	bom := novoDestino(t, nil)
	b.destino(travado.URL, "lento")
	b.destino(bom.URL, "rapido")
	for i := range 100 {
		b.evento("lento", i)
	}
	inicio := time.Now()
	for i := range 50 {
		b.evento("rapido", i)
	}
	ate(t, "50 avisos rápidos", func() bool { return len(bom.recebidos()) == 50 })
	if d := time.Since(inicio); d > 1500*time.Millisecond {
		t.Errorf("os avisos rápidos levaram %s atrás de um destino travado", d)
	}
	if m := maximo.Load(); m > 4 {
		t.Errorf("%d conexões ao mesmo tempo com um destino, limite 4", m)
	}
}

func TestTrocaDeSegredoSemPerderAvisos(t *testing.T) {
	t.Parallel()
	b, d := montar(t), novoDestino(t, nil)
	id, antigo := b.destino(d.URL)
	novo := b.pedir(200, "POST", "/v1/destinos/"+id+"/segredo", nil)["segredo"].(string)
	b.evento("a", 1)
	b.esperarEstado("entregue", 1)
	certo(t, confere(t, d.recebidos()[0], antigo))
	certo(t, confere(t, d.recebidos()[0], novo))
	_, err := b.banco.Pool().Exec(context.Background(), `update destino set anterior_ate = now()`)
	certo(t, err)
	b.evento("a", 2)
	b.esperarEstado("entregue", 2)
	certo(t, confere(t, d.recebidos()[1], novo))
	if confere(t, d.recebidos()[1], antigo) == nil {
		t.Error("o segredo antigo continua valendo depois do prazo")
	}
	var claro bool
	certo(t, b.banco.Pool().QueryRow(context.Background(), `select position($1::bytea in segredo) > 0 from destino`, func() []byte { s, _ := assinatura.LerSegredo(novo); return s }()).Scan(&claro))
	if claro {
		t.Error("o segredo está legível no banco")
	}
}

func TestDesligarTerminaOQueComecou(t *testing.T) {
	t.Parallel()
	b := montar(t)
	chegou := make(chan struct{}, 1)
	d := novoDestino(t, func(int, http.ResponseWriter) { chegou <- struct{}{}; time.Sleep(500 * time.Millisecond) })
	b.destino(d.URL)
	b.evento("a", 1)
	<-chegou
	b.parar()
	if len(b.entregas("estado=entregue")) != 1 {
		t.Error("a entrega em andamento não foi registrada")
	}
}

func TestLimpeza(t *testing.T) {
	t.Parallel()
	b := montar(t, func(c *motor.Config) { c.Esperas = []time.Duration{time.Hour} })
	bom, ruim := novoDestino(t, nil), novoDestino(t, func(_ int, w http.ResponseWriter) { w.WriteHeader(500) })
	b.destino(bom.URL, "bom")
	id, _ := b.destino(ruim.URL, "ruim")
	b.evento("bom", 1)
	b.evento("ruim", 1)
	b.esperarEstado("entregue", 1)
	ate(t, "falha registrada", func() bool { return len(b.entregas("estado=pendente")[0]["tentativas"].([]any)) == 1 })
	limpar := func(quer int64) {
		t.Helper()
		if n, err := b.banco.Limpar(context.Background(), 0); err != nil || n != quer {
			t.Fatalf("apagou %d (%v), esperado %d", n, err, quer)
		}
	}
	limpar(1) // o que ainda será tentado fica
	b.pedir(200, "PATCH", "/v1/destinos/"+id, objeto{"ativo": false})
	limpar(1)
}
