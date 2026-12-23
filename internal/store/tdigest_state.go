package store

// TDigestState is a t-digest as Redis saves it: compressed, so every
// centroid is merged.
type TDigestState struct {
	Compression, Min, Max           float64
	Cap, MergedNodes, UnmergedNodes int64
	TotalCompressions               int64
	MergedWeight, UnmergedWeight    int64
	Means                           []float64
	Weights                         []int64
}

// RedisTDigest is a t-digest that can give its saved form.
type RedisTDigest interface {
	RedisTDigestState() (TDigestState, error)
}

// LoadRedisTDigest builds a t-digest from its saved form; the package
// implementing t-digests sets it.
var LoadRedisTDigest func(TDigestState) (Value, error)
