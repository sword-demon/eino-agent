package rag

// scored is the minimal shape the top-K cap works on. The three ranked types
// (RankedDoc, RankedChunk, Fused) share ID+Score fields.
type scored interface {
	getID() string
	getScore() float64
}

// topKCapped keeps the topK highest-scoring items in descending order using
// an insertion sort capped at topK: the candidate set can be the whole
// corpus but callers want only the first few. Shared by the BM25 search, the
// cosine search and the RRF fusion — three copies of one shape.
func topKCapped[T scored](items []T, topK int) []T {
	if topK <= 0 {
		return nil
	}
	top := make([]T, 0, min(topK, len(items)))
	for _, item := range items {
		pos := len(top)
		if pos == topK && top[pos-1].getScore() >= item.getScore() {
			continue
		}
		if pos < topK {
			top = append(top, item)
		} else {
			top[pos-1] = item
		}
		for i := len(top) - 1; i > 0 && top[i].getScore() > top[i-1].getScore(); i-- {
			top[i], top[i-1] = top[i-1], top[i]
		}
	}
	return top
}
