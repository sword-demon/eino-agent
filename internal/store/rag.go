package store

import (
	"bytes"
	"context"
	"encoding/gob"
	"errors"
	"fmt"
	"strings"

	"gorm.io/gorm"
)

// RAGChunk is one indexed slice of a workspace file, optionally carrying its
// embedding. Vector is nil for chunks indexed without an embedding backend.
// ContentHash is the chunker's SHA-256 (first 8 bytes hex): the rebuild
// pipeline compares it to skip files whose content did not change.
type RAGChunk struct {
	ID          uint   `gorm:"primaryKey"`
	RootHash    string `gorm:"column:root_hash;type:text;not null;index:idx_rag_chunks_root_path,priority:1"`
	Path        string `gorm:"type:text;not null;index:idx_rag_chunks_root_path,priority:2;index:idx_rag_chunks_path"`
	StartLine   int    `gorm:"not null"`
	EndLine     int    `gorm:"not null"`
	ContentHash string `gorm:"column:content_hash;type:text;not null;default:''"`
	Content     string `gorm:"type:text;not null"`
	Vector      []byte `gorm:"type:blob"`
}

func (RAGChunk) TableName() string {
	return "rag_chunks"
}

// StoredRAGChunk is a loaded chunk with its vector decoded back to floats.
type StoredRAGChunk struct {
	Path        string
	StartLine   int
	EndLine     int
	ContentHash string
	Content     string
	Vector      []float64
}

// StoreRAGChunks replaces every stored chunk of one file path: the old rows
// for that path are deleted before the new ones are written, so a rebuild
// never leaves stale chunks behind. All files go under one root, whose hash
// lets startup detect a workspace switch (D5).
func (s *Store) StoreRAGChunks(ctx context.Context, rootHash string, chunks []RAGChunkInput) ([]uint, error) {
	rootHash = strings.TrimSpace(rootHash)
	if rootHash == "" {
		return nil, errors.New("root hash is required")
	}
	if len(chunks) == 0 {
		return nil, nil
	}
	ids := make([]uint, 0, len(chunks))
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		paths := make(map[string]bool, len(chunks))
		for i := range chunks {
			input := &chunks[i]
			input.Path = strings.TrimSpace(input.Path)
			if input.Path == "" {
				return fmt.Errorf("chunk %d: path is required", i)
			}
			if input.StartLine < 1 || input.EndLine < input.StartLine {
				return fmt.Errorf("chunk %d (%s): invalid line range [%d,%d]", i, input.Path, input.StartLine, input.EndLine)
			}
			paths[input.Path] = true
		}
		for path := range paths {
			if err := tx.Where("root_hash = ? AND path = ?", rootHash, path).Delete(&RAGChunk{}).Error; err != nil {
				return fmt.Errorf("delete old chunks of %s: %w", path, err)
			}
		}
		for i := range chunks {
			row := RAGChunk{
				RootHash:    rootHash,
				Path:        chunks[i].Path,
				StartLine:   chunks[i].StartLine,
				EndLine:     chunks[i].EndLine,
				ContentHash: chunks[i].ContentHash,
				Content:     chunks[i].Content,
			}
			if chunks[i].Vector != nil {
				blob, err := encodeVector(chunks[i].Vector)
				if err != nil {
					return fmt.Errorf("chunk %d (%s): encode vector: %w", i, chunks[i].Path, err)
				}
				row.Vector = blob
			}
			if err := tx.Create(&row).Error; err != nil {
				return fmt.Errorf("store chunk %s: %w", chunks[i].Path, err)
			}
			ids = append(ids, row.ID)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return ids, nil
}

// RAGChunkInput is one chunk as the indexing pipeline hands it in.
type RAGChunkInput struct {
	Path        string
	StartLine   int
	EndLine     int
	ContentHash string
	Content     string
	Vector      []float64
}

// LoadRAGChunks loads every chunk stored under a root hash, vectors decoded.
func (s *Store) LoadRAGChunks(ctx context.Context, rootHash string) ([]StoredRAGChunk, error) {
	rootHash = strings.TrimSpace(rootHash)
	if rootHash == "" {
		return nil, errors.New("root hash is required")
	}
	var rows []RAGChunk
	if err := s.db.WithContext(ctx).
		Where("root_hash = ?", rootHash).
		Order("path ASC, start_line ASC, id ASC").
		Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("load rag chunks: %w", err)
	}
	out := make([]StoredRAGChunk, 0, len(rows))
	for _, row := range rows {
		chunk := StoredRAGChunk{
			Path:        row.Path,
			StartLine:   row.StartLine,
			EndLine:     row.EndLine,
			ContentHash: row.ContentHash,
			Content:     row.Content,
		}
		if len(row.Vector) > 0 {
			vec, err := decodeVector(row.Vector)
			if err != nil {
				return nil, fmt.Errorf("chunk %s [%d]: %w", row.Path, row.StartLine, err)
			}
			chunk.Vector = vec
		}
		out = append(out, chunk)
	}
	return out, nil
}

// RAGChunkCount returns how many chunks are stored under a root hash.
func (s *Store) RAGChunkCount(ctx context.Context, rootHash string) (int, error) {
	rootHash = strings.TrimSpace(rootHash)
	if rootHash == "" {
		return 0, errors.New("root hash is required")
	}
	var count int64
	if err := s.db.WithContext(ctx).Model(&RAGChunk{}).
		Where("root_hash = ?", rootHash).
		Count(&count).Error; err != nil {
		return 0, fmt.Errorf("count rag chunks: %w", err)
	}
	return int(count), nil
}

// DistinctRAGRootHashes lists every workspace root hash that has chunks
// stored. More than one distinct hash — or one different from the current
// workspace — means the index is stale relative to the workspace (D5).
func (s *Store) DistinctRAGRootHashes(ctx context.Context) ([]string, error) {
	var hashes []string
	if err := s.db.WithContext(ctx).Model(&RAGChunk{}).
		Distinct("root_hash").
		Pluck("root_hash", &hashes).Error; err != nil {
		return nil, fmt.Errorf("list rag root hashes: %w", err)
	}
	return hashes, nil
}

// DeleteRAGChunksByPath drops every chunk of one file under a root hash.
func (s *Store) DeleteRAGChunksByPath(ctx context.Context, rootHash, path string) error {
	rootHash = strings.TrimSpace(rootHash)
	path = strings.TrimSpace(path)
	if rootHash == "" || path == "" {
		return errors.New("root hash and path are required")
	}
	if err := s.db.WithContext(ctx).
		Where("root_hash = ? AND path = ?", rootHash, path).
		Delete(&RAGChunk{}).Error; err != nil {
		return fmt.Errorf("delete rag chunks of %s: %w", path, err)
	}
	return nil
}

// encodeVector serialises a float64 vector as a gob blob. gob beats JSON here
// on both size (~3x smaller for a dense float64 slice) and decode cost, and
// the blob is only ever read back by this same code, so format ergonomics
// don't matter.
func encodeVector(vec []float64) ([]byte, error) {
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(vec); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func decodeVector(blob []byte) ([]float64, error) {
	var vec []float64
	if err := gob.NewDecoder(bytes.NewReader(blob)).Decode(&vec); err != nil {
		return nil, err
	}
	return vec, nil
}
