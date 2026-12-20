package store

import (
	"bufio"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"sort"
	"syscall"

	"tuktuk/internal/home"
)

const (
	journalName = "events.jsonl"
	// Older readers reject this complete line instead of treating the run as
	// absent and losing its command identities. New readers require it beside
	// the archive and never interpret it as a recoverable live tail.
	legacyGuard      = "{\"format\":\"tuktuk-storage-archive-v1\"}\n"
	archiveName      = "events.archive"
	archiveMagic     = "TUKTUK-ARCHIVE\x00\x01"
	archiveHeader    = len(archiveMagic) + 32 + 8 + sha256.Size
	blockHeader      = 8
	maxArchiveRaw    = 1 << 30
	maxBlocks        = 1024
	maxBlockPacked   = maxRecord + (64 << 10)
	maxArchivePacked = maxArchiveRaw + maxBlocks*((64<<10)+blockHeader) + int64(archiveHeader)
)

var errArchive = errors.New("invalid run archive")

type archiveIndex struct {
	id            string
	size, rawSize int64
	digest        [sha256.Size]byte
	blocks        []archiveBlock
}

type archiveBlock struct {
	offset, rawOffset int64
	packed, raw       int64
}

func journalPath(id string) string { return "runs/" + id + "/" + journalName }
func archivePath(id string) string { return "runs/" + id + "/" + archiveName }

func checkGuard(root *os.Root, path string) error {
	if err := home.Check(root, path); err != nil {
		return err
	}
	f, err := openJournal(root, path, os.O_RDONLY)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := regular(f, int64(len(legacyGuard))); err != nil {
		return err
	}
	var data [len(legacyGuard)]byte
	if _, err := io.ReadFull(f, data[:]); err != nil {
		return err
	}
	if string(data[:]) != legacyGuard {
		return errors.New("invalid archive downgrade guard")
	}
	return nil
}

func openArchive(root *os.Root, path string) (*os.File, error) {
	if err := home.Check(root, path); err != nil {
		return nil, err
	}
	f, err := openJournal(root, path, os.O_RDONLY)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		f.Close()
		return nil, fs.ErrPermission
	}
	return f, nil
}

// The fixed header commits the run ID, total decoded length and SHA-256 of the
// exact JSONL. Each length-prefixed block holds a single gzip member. A reader
// can begin at an indexed block instead of inflating the preceding history.
func indexArchive(f *os.File) (*archiveIndex, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	size := info.Size()
	if size < int64(archiveHeader) || size > maxArchivePacked {
		return nil, errArchive
	}
	var h [archiveHeader]byte
	if _, err := f.ReadAt(h[:], 0); err != nil {
		return nil, err
	}
	id := string(h[len(archiveMagic):len(archiveMagic)+32])
	rawSize := binary.BigEndian.Uint64(h[len(archiveMagic)+32:])
	if string(h[:len(archiveMagic)]) != archiveMagic || !runID.MatchString(id) || rawSize == 0 || rawSize > maxArchiveRaw {
		return nil, errArchive
	}
	idx := &archiveIndex{id: id, size: size, rawSize: int64(rawSize), digest: [sha256.Size]byte(h[archiveHeader-sha256.Size:])}
	var block [blockHeader]byte
	var rawOffset int64
	for offset := int64(archiveHeader); offset < size; {
		if size-offset < blockHeader || len(idx.blocks) == maxBlocks {
			return nil, errArchive
		}
		if _, err := f.ReadAt(block[:], offset); err != nil {
			return nil, err
		}
		offset += blockHeader
		packed := int64(binary.BigEndian.Uint32(block[:4]))
		raw := int64(binary.BigEndian.Uint32(block[4:]))
		if packed <= 0 || packed > maxBlockPacked || packed > size-offset || raw <= 0 || raw > maxRecord || raw > idx.rawSize-rawOffset {
			return nil, errArchive
		}
		idx.blocks = append(idx.blocks, archiveBlock{offset: offset, rawOffset: rawOffset, packed: packed, raw: raw})
		offset += packed
		rawOffset += raw
	}
	if rawOffset != idx.rawSize {
		return nil, errArchive
	}
	return idx, nil
}

func (j *Journal) recoverArchive(f *os.File, id string, replay func(string, *Journal, Event) error) error {
	idx, err := indexArchive(f)
	if err != nil {
		return err
	}
	if id != "" && idx.id != id {
		return fmt.Errorf("%w: wrong run ID", errArchive)
	}
	h := sha256.New()
	stream := &archiveReader{file: f, blocks: idx.blocks}
	torn, err := j.recoverRecords(io.TeeReader(stream, h), idx.id, replay)
	if err != nil {
		return err
	}
	if torn || j.offset(j.Len()) != idx.rawSize || hashSum(h) != idx.digest {
		return errArchive
	}
	j.archive = idx
	return nil
}

func (j Journal) rawReader(f *os.File, start, end int64) (io.Reader, error) {
	if j.archive == nil {
		return io.NewSectionReader(f, start, end-start), nil
	}
	blocks := j.archive.blocks
	first := sort.Search(len(blocks), func(i int) bool { return blocks[i].rawOffset+blocks[i].raw > start })
	if first == len(blocks) {
		return nil, io.ErrUnexpectedEOF
	}
	stream := &archiveReader{file: f, blocks: blocks[first:]}
	if skip := start - blocks[first].rawOffset; skip > 0 {
		if _, err := io.CopyN(io.Discard, stream, skip); err != nil {
			return nil, err
		}
	}
	return io.LimitReader(stream, end-start), nil
}

type archiveReader struct {
	file      *os.File
	blocks    []archiveBlock
	section   io.SectionReader
	buffer    *bufio.Reader
	zip       *gzip.Reader
	remaining int64
	open      bool
}

func (r *archiveReader) next() error {
	if len(r.blocks) == 0 {
		return io.EOF
	}
	block := r.blocks[0]
	r.blocks = r.blocks[1:]
	r.section = *io.NewSectionReader(r.file, block.offset, block.packed)
	if r.buffer == nil {
		r.buffer = bufio.NewReader(&r.section)
	} else {
		r.buffer.Reset(&r.section)
	}
	header, err := r.buffer.Peek(8)
	if err != nil || header[3] != 0 || binary.BigEndian.Uint32(header[4:]) != 0 {
		return fmt.Errorf("%w: unexpected gzip metadata or short header", errArchive)
	}
	if r.zip == nil {
		r.zip, err = gzip.NewReader(r.buffer)
	} else {
		err = r.zip.Reset(r.buffer)
	}
	if err != nil {
		return fmt.Errorf("%w: gzip header: %w", errArchive, err)
	}
	r.zip.Multistream(false)
	r.open, r.remaining = true, block.raw
	return nil
}

func (r *archiveReader) endBlock() error {
	r.open = false
	if r.remaining != 0 {
		return io.ErrUnexpectedEOF
	}
	if _, err := r.buffer.ReadByte(); err != io.EOF {
		return fmt.Errorf("%w: unconsumed gzip block bytes", errArchive)
	}
	return nil
}

func (r *archiveReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for {
		if !r.open {
			if err := r.next(); err != nil {
				return 0, err
			}
		}
		if r.remaining == 0 {
			var extra [1]byte
			n, err := r.zip.Read(extra[:])
			if n != 0 {
				return 0, fmt.Errorf("%w: oversized gzip block", errArchive)
			}
			if err == io.EOF {
				err = r.endBlock()
			}
			if err != nil {
				return 0, err
			}
			continue
		}
		n, err := r.zip.Read(p[:min(int64(len(p)), r.remaining)])
		r.remaining -= int64(n)
		if err == io.EOF {
			err = r.endBlock()
		}
		if n != 0 || err != nil {
			return n, err
		}
	}
}

func hashSum(h hash.Hash) (sum [sha256.Size]byte) {
	h.Sum(sum[:0])
	return sum
}

// encodeArchive copies the verified bytes rather than reserializing events.
func (j Journal) encodeArchive(f *os.File, id string, live *os.File) ([sha256.Size]byte, error) {
	var zero [sha256.Size]byte
	rawSize := j.offset(j.Len())
	if rawSize <= 0 || rawSize > maxArchiveRaw {
		return zero, errors.New("journal exceeds archive bounds or is empty")
	}
	if err := regular(live, rawSize); err != nil {
		return zero, err
	}
	var header [archiveHeader]byte
	copy(header[:], archiveMagic)
	copy(header[len(archiveMagic):], id)
	binary.BigEndian.PutUint64(header[len(archiveMagic)+32:], uint64(rawSize))
	if _, err := f.Write(header[:]); err != nil {
		return zero, err
	}
	h := sha256.New()
	reader := bufio.NewReader(live)
	zip := gzip.NewWriter(f)
	var scratch []byte
	var block [blockHeader]byte
	for first, pos := 0, int64(archiveHeader); first < j.Len(); {
		end, rawStart := first+1, j.offset(first)
		for end < j.Len() && j.offset(end+1)-rawStart <= maxRecord {
			end++
		}
		if _, err := f.Write(block[:]); err != nil {
			return zero, err
		}
		zip.Reset(f)
		for i := first; i < end; i++ {
			line, err := recordLine(reader, &scratch)
			if err != nil || sha256.Sum256(line) != j.records[i].digest {
				return zero, fmt.Errorf("journal changed at record %d", i+1)
			}
			h.Write(line)
			if _, err := zip.Write(line); err != nil {
				return zero, err
			}
		}
		if err := zip.Close(); err != nil {
			return zero, err
		}
		next, err := f.Seek(0, io.SeekCurrent)
		if err != nil {
			return zero, err
		}
		binary.BigEndian.PutUint32(block[:4], uint32(next-pos-blockHeader))
		binary.BigEndian.PutUint32(block[4:], uint32(j.offset(end)-rawStart))
		if _, err := f.WriteAt(block[:], pos); err != nil {
			return zero, err
		}
		first, pos = end, next
	}
	digest := hashSum(h)
	_, err := f.WriteAt(digest[:], int64(archiveHeader-sha256.Size))
	return digest, err
}

func verifyArchive(f *os.File, id string, rawSize int64, digest [sha256.Size]byte) (*archiveIndex, error) {
	idx, err := indexArchive(f)
	if err != nil {
		return nil, err
	}
	if idx.id != id || idx.rawSize != rawSize || idx.digest != digest {
		return nil, errArchive
	}
	h := sha256.New()
	n, err := io.Copy(h, &archiveReader{file: f, blocks: idx.blocks})
	if err != nil {
		return nil, err
	}
	if n != rawSize || hashSum(h) != digest {
		return nil, errArchive
	}
	return idx, nil
}
