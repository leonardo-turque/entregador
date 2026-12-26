// Destino de mentira para ver o Entregador trabalhando. Também serve de exemplo de como receber avisos.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/leonardo-turque/entregador/assinatura"
)

var destinos = []struct {
	caminho, descricao string
	falhas             int
}{
	{"/loja", "Loja (sempre responde)", 0},
	{"/estoque", "Estoque (falha duas vezes)", 2},
	{"/legado", "Sistema antigo (nunca funciona)", 1 << 30},
}

func main() {
	api, eu, chave := os.Getenv("ENTREGADOR_URL"), os.Getenv("MEU_ENDERECO"), os.Getenv("CHAVE_API")
	for _, d := range destinos {
		http.Handle("POST "+d.caminho, receber(cadastrar(api, chave, eu+d.caminho, d.descricao), d.falhas))
	}
	log.Println("destinos cadastrados, esperando avisos")
	log.Fatal(http.ListenAndServe(":9000", nil))
}

func receber(segredo assinatura.Segredo, falhas int) http.Handler {
	var mu sync.Mutex
	vistos := map[string]int{}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 1. Leia o corpo cru, com limite. 2. Confira a assinatura. Só depois confie no conteúdo.
		corpo, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if err != nil {
			http.Error(w, "corpo grande demais", http.StatusRequestEntityTooLarge)
			return
		}
		if err := assinatura.Conferir(r.Header, corpo, segredo, time.Now()); err != nil {
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		id := r.Header.Get(assinatura.CabecalhoID)
		if vistos[id]++; vistos[id] <= falhas {
			http.Error(w, "estou fora do ar, tente depois", http.StatusServiceUnavailable)
			return
		}
		// 3. O mesmo id pode chegar mais de uma vez: guarde os que já tratou e ignore os repetidos.
		log.Printf("recebido %s em %s: %s", id, r.URL.Path, corpo)
		w.WriteHeader(http.StatusNoContent)
	})
}

// cadastrar refaz o cadastro a cada início, porque o segredo só é mostrado uma vez.
func cadastrar(api, chave, url, descricao string) assinatura.Segredo {
	for {
		s, err := tentarCadastrar(api, chave, url, descricao)
		if err == nil {
			return s
		}
		log.Printf("ainda não consegui cadastrar: %v", err)
		time.Sleep(time.Second)
	}
}

func tentarCadastrar(api, chave, url, descricao string) (assinatura.Segredo, error) {
	var lista struct{ Itens []struct{ ID, URL string } }
	if err := chamar("GET", api+"/v1/destinos", chave, nil, &lista); err != nil {
		return nil, err
	}
	for _, d := range lista.Itens {
		if d.URL == url {
			var novo struct{ Segredo string }
			if err := chamar("POST", api+"/v1/destinos/"+d.ID+"/segredo", chave, nil, &novo); err != nil {
				return nil, err
			}
			return assinatura.LerSegredo(novo.Segredo)
		}
	}
	var criado struct{ Segredo string }
	if err := chamar("POST", api+"/v1/destinos", chave, map[string]string{"url": url, "descricao": descricao}, &criado); err != nil {
		return nil, err
	}
	return assinatura.LerSegredo(criado.Segredo)
}

func chamar(metodo, url, chave string, corpo, resposta any) error {
	b, _ := json.Marshal(corpo)
	r, err := http.NewRequest(metodo, url, bytes.NewReader(b))
	if err != nil {
		return err
	}
	r.Header.Set("Authorization", "Bearer "+chave)
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		texto, _ := io.ReadAll(io.LimitReader(resp.Body, 500))
		return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(texto)))
	}
	return json.NewDecoder(resp.Body).Decode(resposta)
}
