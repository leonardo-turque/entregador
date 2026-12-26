package testes

import (
	"net/http"
	"strings"
	"testing"

	"github.com/leonardo-turque/entregador/internal/motor"
)

func TestRedeInternaBloqueada(t *testing.T) {
	t.Parallel()
	b := montar(t, func(c *motor.Config) { c.RedeInterna = false; c.Esperas = nil })
	interno := novoDestino(t, nil)
	for _, u := range []string{interno.URL, "https://127.0.0.1/", "https://169.254.169.254/latest/meta-data", "https://[::1]/", "http://exemplo.com", "https://u:s@exemplo.com"} {
		b.pedir(400, "POST", "/v1/destinos", objeto{"url": u})
	}
	// Um nome passa no cadastro, mas a conexão é recusada quando ele leva à rede interna.
	b.destino(strings.Replace(interno.URL, "http://127.0.0.1", "https://localhost", 1))
	b.evento("a", 1)
	e := b.esperarEstado("desistiu", 1)[0]
	if s := e["tentativas"].([]any)[0].(objeto)["erro"].(string); !strings.HasPrefix(s, "Bloqueado") {
		t.Errorf("erro registrado: %s", s)
	}
	if len(interno.recebidos()) != 0 {
		t.Error("alcançou o servidor interno")
	}
}

func TestSemChaveNaoEntra(t *testing.T) {
	t.Parallel()
	b := montar(t)
	for _, c := range []string{"", "Bearer ", "Bearer errada", chaveAPI, "Basic " + chaveAPI} {
		for _, rota := range []string{"/v1/destinos", "/v1/entregas", "/v1/resumo", "/metrics"} {
			r, _ := http.NewRequest("GET", b.url+rota, nil)
			r.Header.Set("Authorization", c)
			resp, err := http.DefaultClient.Do(r)
			certo(t, err)
			resp.Body.Close()
			if resp.StatusCode != 401 {
				t.Errorf("%s com %q: %d", rota, c, resp.StatusCode)
			}
		}
	}
	b.pedir(200, "GET", "/v1/resumo", nil)
}

func TestPedidosErrados(t *testing.T) {
	t.Parallel()
	b := montar(t)
	for _, c := range []struct {
		quer                   int
		metodo, caminho, corpo string
	}{
		{400, "POST", "/v1/eventos", `{`},
		{400, "POST", "/v1/eventos", `{"tipo":"a"}`},
		{400, "POST", "/v1/eventos", `{"tipo":"Pagamento Aprovado","dados":1}`},
		{400, "POST", "/v1/eventos", `{"tipo":"a","dado":1}`},
		{400, "POST", "/v1/eventos", `{"tipo":"a","dados":1} lixo`},
		{413, "POST", "/v1/eventos", `{"tipo":"a","dados":"` + strings.Repeat("x", 300<<10) + `"}`},
		{400, "POST", "/v1/destinos", `{"url":"http://a.b","eventos":["*"]}`},
		{400, "POST", "/v1/destinos", `{"url":"http://a.b","descricao":"\u0000"}`},
		{404, "PATCH", "/v1/destinos/dst_x", `{"ativo":true}`},
		{404, "DELETE", "/v1/destinos/dst_x", ``},
		{404, "POST", "/v1/destinos/dst_x/segredo", ``},
		{400, "DELETE", "/v1/destinos/%00", ``},
		{404, "GET", "/v1/entregas/99999999999", ``},
		{404, "GET", "/v1/entregas/abc", ``},
		{404, "POST", "/v1/entregas/99999999999/repetir", ``},
		{400, "GET", "/v1/entregas?estado=x", ``},
		{400, "GET", "/v1/entregas?antes=-1", ``},
	} {
		b.pedir(c.quer, c.metodo, c.caminho, c.corpo)
	}
}
