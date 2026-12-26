// Package rede faz os pedidos HTTP aos destinos sem deixar que um endereço malicioso
// alcance a rede interna de quem hospeda o Entregador (SSRF).
package rede

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"syscall"
	"time"
)

var ErrEnderecoInterno = errors.New("o endereço aponta para uma rede interna")

// Faixas que o pacote netip não considera privadas, mas que não são internet pública.
// As da última linha embutem um IPv4 dentro de um IPv6 e serviriam de atalho para a rede interna.
var reservadas = func() (p []netip.Prefix) {
	for _, s := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15", "198.51.100.0/24",
		"203.0.113.0/24", "240.0.0.0/4", "2001:db8::/32", "fec0::/10",
		"::/96", "64:ff9b::/96", "64:ff9b:1::/48", "2001::/32", "2002::/16"} {
		p = append(p, netip.MustParsePrefix(s))
	}
	return
}()

func Publico(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}
	for _, p := range reservadas {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

// ValidarURL recusa cedo o que nunca funcionaria. A proteção de verdade está em NovoCliente.
func ValidarURL(texto string, permitirInterna bool) error {
	u, err := url.Parse(texto)
	switch {
	case err != nil || u.Host == "" || u.Hostname() == "":
		return errors.New("endereço inválido")
	case u.User != nil:
		return errors.New("não coloque usuário e senha no endereço")
	case u.Scheme != "https" && !(permitirInterna && u.Scheme == "http"):
		return errors.New("o endereço precisa começar com https://")
	}
	if ip, err := netip.ParseAddr(u.Hostname()); err == nil && !permitirInterna && !Publico(ip) {
		return ErrEnderecoInterno
	}
	return nil
}

// NovoCliente confere o IP no momento de conectar, depois da consulta ao DNS. Conferir antes não basta:
// o dono do domínio pode responder um IP público na conferência e um interno na conexão.
func NovoCliente(espera time.Duration, permitirInterna bool) *http.Client {
	discador := &net.Dialer{Timeout: 5 * time.Second}
	if !permitirInterna {
		discador.Control = func(_, endereco string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(endereco)
			if err != nil {
				return err
			}
			if !Publico(ap.Addr()) {
				return fmt.Errorf("%w (%s)", ErrEnderecoInterno, ap.Addr())
			}
			return nil
		}
	}
	return &http.Client{
		Timeout: espera,
		// Sem Proxy: um proxy do ambiente faria a conexão por nós e pularia a conferência acima.
		Transport: &http.Transport{DialContext: discador.DialContext, ForceAttemptHTTP2: true, TLSHandshakeTimeout: 5 * time.Second,
			MaxIdleConns: 256, MaxIdleConnsPerHost: 16, IdleConnTimeout: 60 * time.Second, MaxResponseHeaderBytes: 32 << 10},
		// Redirecionamento conta como falha: o dono deve corrigir o endereço cadastrado.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}
