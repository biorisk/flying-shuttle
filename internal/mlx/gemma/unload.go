package gemma

import "github.com/biorisk/flying-shuttle/internal/mlx"

// Close frees the model's weights and closes the per-layer embedding file.
func (m *Model) Close() {
	for _, a := range m.w {
		mlx.Release(a)
	}
	mlx.Release(m.fullFreqs)
	if m.rows != nil && m.rows.file != nil {
		m.rows.file.Close()
	}
	*m = Model{}
	mlx.ClearCache()
}
