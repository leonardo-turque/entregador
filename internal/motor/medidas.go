package motor

import (
	"fmt"
	"io"
	"sync/atomic"

	"github.com/leonardo-turque/entregador/internal/banco"
)

var faixas = [...]float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 15}

// Medidas no formato de texto do Prometheus, sem depender da biblioteca dele.
type Medidas struct {
	entregues, novas, desistencias atomic.Int64
	porFaixa                       [len(faixas) + 1]atomic.Int64
	somaMicros                     atomic.Int64
}

func (m *Medidas) contar(r banco.Resultado) {
	[...]*atomic.Int64{&m.entregues, &m.novas, &m.desistencias}[r.Desfecho].Add(1)
	s, i := r.Duracao.Seconds(), 0
	for i < len(faixas) && s > faixas[i] {
		i++
	}
	m.porFaixa[i].Add(1)
	m.somaMicros.Add(r.Duracao.Microseconds())
}

func (m *Medidas) Escrever(w io.Writer, r banco.Resumo) {
	fmt.Fprintf(w, "# TYPE entregador_tentativas_total counter\n")
	fmt.Fprintf(w, "entregador_tentativas_total{desfecho=\"entregue\"} %d\n", m.entregues.Load())
	fmt.Fprintf(w, "entregador_tentativas_total{desfecho=\"falhou\"} %d\n", m.novas.Load())
	fmt.Fprintf(w, "entregador_tentativas_total{desfecho=\"desistiu\"} %d\n", m.desistencias.Load())
	fmt.Fprintf(w, "# TYPE entregador_tentativa_segundos histogram\n")
	var total int64
	for i, f := range faixas {
		total += m.porFaixa[i].Load()
		fmt.Fprintf(w, "entregador_tentativa_segundos_bucket{le=\"%g\"} %d\n", f, total)
	}
	total += m.porFaixa[len(faixas)].Load()
	fmt.Fprintf(w, "entregador_tentativa_segundos_bucket{le=\"+Inf\"} %d\nentregador_tentativa_segundos_sum %g\nentregador_tentativa_segundos_count %d\n",
		total, float64(m.somaMicros.Load())/1e6, total)
	fmt.Fprintf(w, "# TYPE entregador_pendentes gauge\nentregador_pendentes %d\n", r.Pendentes)
	fmt.Fprintf(w, "# TYPE entregador_atraso_segundos gauge\nentregador_atraso_segundos %g\n", r.AtrasoSegundos)
	fmt.Fprintf(w, "# TYPE entregador_destinos_pausados gauge\nentregador_destinos_pausados %d\n", r.DestinosPausados)
}
