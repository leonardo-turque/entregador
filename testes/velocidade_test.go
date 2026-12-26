package testes

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/leonardo-turque/entregador/internal/motor"
)

// Só roda com MEDIR=1. Mede com um milhão de entregas antigas no banco, porque uma fila vazia sempre parece rápida.
func TestVelocidade(t *testing.T) {
	if os.Getenv("MEDIR") == "" {
		t.Skip("defina MEDIR=1 para medir")
	}
	const destinos, eventos, clientes = 10, 2000, 32
	b := montar(t, func(c *motor.Config) { c.Simultaneas, c.PorDestino, c.Sondagem = 256, 32, time.Second })
	var chegaram atomic.Int64
	s := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { chegaram.Add(1) }))
	defer s.Close()
	for i := range destinos {
		b.destino(fmt.Sprintf("%s/%d", s.URL, i))
	}
	_, err := b.banco.Pool().Exec(context.Background(), `
		with v as (insert into evento (id, tipo, corpo, resumo_pedido, criado_em) select 'velho_' || i, 'a', '{"type":"a","data":1}', '', now() - interval '2 days' from generate_series(1, 100000) i returning id),
		e as (insert into entrega (evento, destino, estado, tentativas, concluida_em) select v.id, d.id, case when random() < 0.001 then 'desistiu' else 'entregue' end, 1, now() - interval '2 days' from v, destino d returning id)
		insert into tentativa select id, 1, now() - interval '2 days', 40, 200 from e`)
	certo(t, err)
	_, err = b.banco.Pool().Exec(context.Background(), `vacuum analyze`)
	certo(t, err)

	inicio := time.Now()
	var g sync.WaitGroup
	var proximo atomic.Int64
	for range clientes {
		g.Go(func() {
			for i := proximo.Add(1); i <= eventos; i = proximo.Add(1) {
				if codigo, o, err := pedir(b.url, "POST", "/v1/eventos", objeto{"tipo": "a", "dados": i}); codigo != 202 {
					t.Error(codigo, o, err)
					return
				}
			}
		})
	}
	g.Wait()
	aceite := time.Since(inicio)
	for fim := time.Now().Add(90 * time.Second); time.Now().Before(fim); time.Sleep(20 * time.Millisecond) {
		if b.pedir(200, "GET", "/v1/resumo", nil)["pendentes"] == 0.0 {
			break
		}
	}
	total := time.Since(inicio)
	t.Logf("%d eventos aceitos em %s (%.0f/s); %d entregas em %s (%.0f/s)", eventos, aceite.Round(time.Millisecond), eventos/aceite.Seconds(),
		chegaram.Load(), total.Round(time.Millisecond), float64(chegaram.Load())/total.Seconds())
	if chegaram.Load() != destinos*eventos {
		t.Errorf("chegaram %d, esperado %d", chegaram.Load(), destinos*eventos)
	}
	for _, c := range []string{"entregas", "entregas?estado=desistiu", "entregas?estado=pendente", "resumo"} {
		i := time.Now()
		b.pedir(200, "GET", "/v1/"+c, nil)
		t.Logf("%-28s %s", c, time.Since(i).Round(time.Millisecond))
	}
}
