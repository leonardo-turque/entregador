package rede

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestPublico(t *testing.T) {
	for ip, quer := range map[string]bool{"8.8.8.8": true, "2606:4700::1111": true, "127.0.0.1": false, "10.0.0.5": false, "172.17.0.1": false,
		"192.168.0.1": false, "169.254.169.254": false, "100.64.0.1": false, "0.0.0.0": false, "::1": false, "fd00::1": false, "fe80::1": false,
		"::ffff:127.0.0.1": false, "::ffff:8.8.8.8": true, "64:ff9b::7f00:1": false, "2002:7f00:1::": false, "224.0.0.1": false, "255.255.255.255": false} {
		if got := Publico(netip.MustParseAddr(ip)); got != quer {
			t.Errorf("Publico(%s) = %v", ip, got)
		}
	}
}

func TestValidarURL(t *testing.T) {
	for _, u := range []string{"http://exemplo.com", "https://", "ftp://exemplo.com", "https://10.0.0.1/x", "https://[::1]/", "https://a:b@exemplo.com", "exemplo.com", "://"} {
		if ValidarURL(u, false) == nil {
			t.Errorf("%s deveria ser recusado", u)
		}
	}
	if err := ValidarURL("https://exemplo.com/webhooks?loja=1", false); err != nil {
		t.Error(err)
	}
}

func TestClienteNaoAlcancaRedeInternaNemPeloNome(t *testing.T) {
	chamado := false
	s := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { chamado = true }))
	defer s.Close()
	// "localhost" passa por qualquer conferência de texto; só a conferência do IP na conexão o barra.
	for _, u := range []string{s.URL, strings.Replace(s.URL, "127.0.0.1", "localhost", 1)} {
		if _, err := NovoCliente(time.Second, false).Get(u); !errors.Is(err, ErrEnderecoInterno) {
			t.Errorf("%s: err = %v", u, err)
		}
	}
	if chamado {
		t.Error("o servidor interno foi alcançado")
	}
}
