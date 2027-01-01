package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql"
	"github.com/prometheus/prometheus/promql/parser"
	"github.com/prometheus/prometheus/util/annotations"
)

// jsonWriter writes the Prometheus API v1 JSON shape, mirroring
// web/api/v1/json_codec.go and util/jsonutil/marshal.go: timestamps are
// seconds with a 3-digit fraction only when non-zero; values are quoted
// strconv.AppendFloat(f, fmt, -1, 64) with 'e' when 0 < |f| < 1e-6 or
// |f| >= 1e21, so NaN/+Inf/-Inf become "NaN"/"+Inf"/"-Inf".
type jsonWriter struct {
	w   *bufio.Writer
	err error
}

func (j *jsonWriter) bytes(b []byte) {
	if j.err != nil {
		return
	}
	_, j.err = j.w.Write(b)
}

func (j *jsonWriter) raw(s string) {
	j.bytes([]byte(s))
}

func (j *jsonWriter) byte(c byte) {
	if j.err != nil {
		return
	}
	j.err = j.w.WriteByte(c)
}

func (j *jsonWriter) str(s string) {
	b, err := json.Marshal(s)
	if err != nil {
		j.err = err
		return
	}
	j.bytes(b)
}

func (j *jsonWriter) timestamp(ms int64) {
	var buf [32]byte
	b := buf[:0]
	t := ms
	if t < 0 {
		b = append(b, '-')
		t = -t
	}
	b = strconv.AppendInt(b, t/1000, 10)
	frac := t % 1000
	if frac != 0 {
		b = append(b, '.')
		if frac < 100 {
			b = append(b, '0')
		}
		if frac < 10 {
			b = append(b, '0')
		}
		b = strconv.AppendInt(b, frac, 10)
	}
	j.bytes(b)
}

func (j *jsonWriter) float(f float64) {
	var buf [64]byte
	b := buf[:0]
	b = append(b, '"')
	abs := math.Abs(f)
	format := byte('f')
	if abs != 0 && (abs < 1e-6 || abs >= 1e21) {
		format = 'e'
	}
	b = strconv.AppendFloat(b, f, format, -1, 64)
	b = append(b, '"')
	j.bytes(b)
}

func (j *jsonWriter) labelSet(ls labels.Labels) {
	j.byte('{')
	first := true
	for _, l := range ls {
		if !first {
			j.byte(',')
		}
		first = false
		j.str(l.Name)
		j.byte(':')
		j.str(l.Value)
	}
	j.byte('}')
}

// encodeSuccess writes a successful query response.
func encodeSuccess(w io.Writer, value parser.Value, warnings annotations.Annotations, query string) error {
	bw := bufio.NewWriterSize(w, 64*1024)
	j := &jsonWriter{w: bw}
	warn, info := warnings.AsStrings(query, 10, 10)
	j.raw(`{"status":"success","data":{"resultType":`)
	j.str(string(value.Type()))
	j.raw(`,"result":`)
	switch v := value.(type) {
	case promql.Matrix:
		j.byte('[')
		for i := range v {
			if i > 0 {
				j.byte(',')
			}
			ser := &v[i]
			j.raw(`{"metric":`)
			j.labelSet(ser.Metric)
			if len(ser.Floats) > 0 {
				j.raw(`,"values":[`)
				for k, p := range ser.Floats {
					if k > 0 {
						j.byte(',')
					}
					j.byte('[')
					j.timestamp(p.T)
					j.byte(',')
					j.float(p.F)
					j.byte(']')
				}
				j.byte(']')
			}
			j.byte('}')
		}
		j.byte(']')
	case promql.Vector:
		j.byte('[')
		for i := range v {
			if i > 0 {
				j.byte(',')
			}
			s := &v[i]
			j.raw(`{"metric":`)
			j.labelSet(s.Metric)
			j.raw(`,"value":[`)
			j.timestamp(s.T)
			j.byte(',')
			j.float(s.F)
			j.byte(']')
			j.byte('}')
		}
		j.byte(']')
	case promql.Scalar:
		j.byte('[')
		j.timestamp(v.T)
		j.byte(',')
		j.float(v.V)
		j.byte(']')
	case promql.String:
		j.byte('[')
		j.timestamp(v.T)
		j.byte(',')
		j.str(v.V)
		j.byte(']')
	default:
		return fmt.Errorf("unsupported result type %T", value)
	}
	j.raw(`}`)
	if len(warn) > 0 {
		j.raw(`,"warnings":[`)
		for i, s := range warn {
			if i > 0 {
				j.byte(',')
			}
			j.str(s)
		}
		j.byte(']')
	}
	if len(info) > 0 {
		j.raw(`,"infos":[`)
		for i, s := range info {
			if i > 0 {
				j.byte(',')
			}
			j.str(s)
		}
		j.byte(']')
	}
	j.byte('}')
	if j.err != nil {
		return j.err
	}
	return bw.Flush()
}

// writeError writes a Prometheus-style error response.
func writeError(w http.ResponseWriter, code int, errType, msg string) {
	resp := struct {
		Status    string `json:"status"`
		ErrorType string `json:"errorType"`
		Error     string `json:"error"`
	}{
		Status:    "error",
		ErrorType: errType,
		Error:     msg,
	}
	b, err := json.Marshal(resp)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(b)
}
