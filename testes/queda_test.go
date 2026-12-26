package testes

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// Dois processos de verdade dividem a mesma fila e um deles é morto sem aviso (SIGKILL) no meio do trabalho.
// Nenhum aviso pode sumir, e só o que estava em andamento no processo morto pode chegar duas vezes.
func TestProcessoMortoNaoPerdeAvisos(t *testing.T) {
	t.Parallel()
	url := novoBanco(t)
	binario := filepath.Join(t.TempDir(), "entregador")
	if saida, err := exec.Command("go", "build", "-o", binario, "../cmd/entregador").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, saida)
	}
	iniciar := func() (*exec.Cmd, string) {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		certo(t, err)
		porta := l.Addr().(*net.TCPAddr).Port
		l.Close()
		c := exec.Command(binario)
		c.Env = append(os.Environ(), "BANCO_URL="+url, "CHAVE_API="+chaveAPI, "CHAVE_MESTRA="+chaveMestra, fmt.Sprintf("PORTA=%d", porta),
			"PERMITIR_REDE_INTERNA=true", "TEMPO_LIMITE=1s", "RESERVA=2s", "POR_DESTINO=8")
		certo(t, c.Start())
		t.Cleanup(func() { c.Process.Kill(); c.Wait() })
		base := fmt.Sprintf("http://127.0.0.1:%d", porta)
		ate(t, "processo no ar", func() bool { codigo, _, _ := pedir(base, "GET", "/v1/resumo", nil); return codigo == 200 })
		return c, base
	}
	vitima, a := iniciar()
	_, b := iniciar()

	d := novoDestino(t, func(int, http.ResponseWriter) { time.Sleep(50 * time.Millisecond) })
	codigo, o, err := pedir(a, "POST", "/v1/destinos", objeto{"url": d.URL})
	if codigo != 201 {
		t.Fatal(codigo, o, err)
	}
	// Pausado, para a fila encher antes de os dois processos começarem juntos.
	ativar := func(base string, sim bool) {
		codigo, o, err := pedir(base, "PATCH", "/v1/destinos/"+o["id"].(string), objeto{"ativo": sim})
		if codigo != 200 {
			t.Fatal(codigo, o, err)
		}
	}
	ativar(b, false)
	const total = 400
	aceitos := map[string]bool{}
	for i := range total {
		codigo, o, err := pedir([]string{a, b}[i%2], "POST", "/v1/eventos", objeto{"tipo": "a", "dados": i})
		if codigo != 202 {
			t.Fatal(codigo, o, err)
		}
		aceitos[o["id"].(string)] = true
	}
	ativar(b, true)
	ativar(a, true) // acorda os dois
	ate(t, "trabalho pela metade", func() bool { return len(d.recebidos()) > total/4 })
	certo(t, vitima.Process.Kill())
	noMeio := len(d.recebidos())

	ate(t, "fila vazia", func() bool { _, o, _ := pedir(b, "GET", "/v1/resumo", nil); return o["pendentes"] == 0.0 })
	vezes := map[string]int{}
	for _, r := range d.recebidos() {
		vezes[r.cabecalho.Get("webhook-id")]++
	}
	repetidos := 0
	for id := range aceitos {
		if vezes[id] == 0 {
			t.Errorf("aviso %s aceito e nunca entregue", id)
		}
		repetidos += max(0, vezes[id]-1)
	}
	if repetidos > 8 || noMeio > total/2 {
		t.Errorf("%d repetidos (máximo 8); morto depois de %d de %d", repetidos, noMeio, total)
	}
	if repetidos == 0 {
		t.Error("o processo morto estava parado; o teste não provou nada")
	}
	t.Logf("morto depois de %d de %d; %d chegaram duas vezes, 0 perdidos", noMeio, total, repetidos)
}
