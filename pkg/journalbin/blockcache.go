package journalbin

import "io"

// blockCache is an io.ReaderAt over a file that reads it in blocks and
// keeps the last ones read. Iter rebuilds an entry from one read for
// its header, one for its body and two for each field it names, and
// made each of them a pread of its own: listing an older boot from 89
// MB of journal spent more than half its time in the kernel on reads
// of 16 to 100 bytes. The fields an entry shares with earlier ones
// (its host name, its priority) lie far behind it, so one window would
// not do; a set of blocks holds both the place being walked and the
// few places those fields are in.
//
// MultiReader.Iter, which lists the boots for -b -N and --list-boots,
// read every entry the same way and is served the same way.
//
// It serves one Iter and is dropped after it: a file still being
// written changes under a reader, in its header and its chains, and a
// longer-lived cache would hand out what is no longer there.
type blockCache struct {
	src    io.ReaderAt
	blocks map[int64][]byte
	order  []int64 // the cached blocks, oldest first
}

const (
	cacheBlockSize = 64 << 10
	cacheBlocks    = 128 // 8 MiB at most
)

func newBlockCache(src io.ReaderAt) *blockCache {
	return &blockCache{src: src, blocks: make(map[int64][]byte, cacheBlocks)}
}

// ReadAt fills p from off, as io.ReaderAt says: a read the file ends
// in returns what there was and io.EOF.
func (c *blockCache) ReadAt(p []byte, off int64) (int, error) {
	if len(p) >= cacheBlockSize {
		return c.src.ReadAt(p, off)
	}
	n := 0
	for n < len(p) {
		b, err := c.block((off + int64(n)) / cacheBlockSize)
		if err != nil {
			return n, err
		}
		in := int((off + int64(n)) % cacheBlockSize)
		if in >= len(b) {
			return n, io.EOF
		}
		n += copy(p[n:], b[in:])
	}
	return n, nil
}

// block returns block i, shorter than a block where the file ends.
func (c *blockCache) block(i int64) ([]byte, error) {
	if b, ok := c.blocks[i]; ok {
		return b, nil
	}
	var b []byte
	if len(c.order) == cacheBlocks {
		old := c.order[0]
		c.order = c.order[1:]
		b = c.blocks[old][:cacheBlockSize]
		delete(c.blocks, old)
	} else {
		b = make([]byte, cacheBlockSize)
	}
	n, err := c.src.ReadAt(b, i*cacheBlockSize)
	if err != nil && err != io.EOF {
		return nil, err
	}
	b = b[:n]
	c.blocks[i] = b
	c.order = append(c.order, i)
	return b, nil
}
