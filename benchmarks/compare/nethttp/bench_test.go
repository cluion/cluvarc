package main

import (
	"testing"

	"github.com/cluion/cluvarc/benchmarks/compare/scenario"
)

func BenchmarkScenario(b *testing.B) { scenario.Bench(b, handler) }
