package assinatura

import (
	"errors"
	"net/http"
	"testing"
	"time"
)

// Valores publicados nos testes das bibliotecas oficiais do Standard Webhooks.
func TestIgualAsBibliotecasOficiais(t *testing.T) {
	s, err := LerSegredo("whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw")
	if err != nil {
		t.Fatal(err)
	}
	h := http.Header{}
	Assinar(h, "msg_p5jXN8AQM9LWM0D4loKWxJek", time.Unix(1614265330, 0), []byte(`{"test": 2432232314}`), s)
	if got, want := h.Get(CabecalhoAssinatura), "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE="; got != want {
		t.Fatalf("assinatura %s, esperada %s", got, want)
	}
}

func TestConferir(t *testing.T) {
	agora, corpo := time.Now(), []byte(`{"a":1}`)
	atual, antigo, outro := NovoSegredo(), NovoSegredo(), NovoSegredo()
	casos := []struct {
		nome    string
		mexer   func(http.Header)
		corpo   string
		segredo Segredo
		quer    error
	}{
		{"segredo atual", nil, `{"a":1}`, atual, nil},
		{"segredo antigo durante a troca", nil, `{"a":1}`, antigo, nil},
		{"segredo de outro destino", nil, `{"a":1}`, outro, ErrAssinatura},
		{"corpo alterado", nil, `{"a":2}`, atual, ErrAssinatura},
		{"id alterado", func(h http.Header) { h.Set(CabecalhoID, "msg_x") }, `{"a":1}`, atual, ErrAssinatura},
		{"aviso velho", func(h http.Header) { h.Set(CabecalhoHorario, "1614265330") }, `{"a":1}`, atual, ErrHorario},
		{"sem assinatura", func(h http.Header) { h.Del(CabecalhoAssinatura) }, `{"a":1}`, atual, ErrAssinatura},
		{"sem cabeçalhos", func(h http.Header) { clear(h) }, `{"a":1}`, atual, ErrCabecalhos},
	}
	for _, c := range casos {
		t.Run(c.nome, func(t *testing.T) {
			h := http.Header{}
			Assinar(h, "msg_1", agora, corpo, atual, antigo)
			if c.mexer != nil {
				c.mexer(h)
			}
			if err := Conferir(h, []byte(c.corpo), c.segredo, agora); !errors.Is(err, c.quer) {
				t.Fatalf("err = %v, esperado %v", err, c.quer)
			}
		})
	}
}
