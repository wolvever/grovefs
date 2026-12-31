package packfs

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path"
	"runtime"
	"slices"
	"strings"

	base "github.com/wolvever/base-go/sdk"
)

type Options struct {
	// ReuseFiles builds a disposable index of verified files for one upload.
	ReuseFiles  bool
	reuseSource map[string]File
	// ChunkFiles negotiates content-defined chunks for large files before upload.
	ChunkFiles bool
	// CASCache enables a content-addressed local checkout cache under CacheDir.
	CASCache bool
	// CASMaxBytes caps the local CAS cache size in bytes (zero defaults to 512 MiB).
	CASMaxBytes int64
	// Paths allows SyncChanges to publish disjoint edits after the base advances.
	Paths bool

	// PartMiB selects the preferred part size for standalone files. Zero means 64.
	PartMiB                                            int
	Workers, ScanWorkers                               int
	previousRevision                                   string
	changeDelta                                        *changeDelta
	pipeline, verifiedZIP, checkBase                   bool
	chunkCandidate                                     bool
	pending                                            *pendingCommit
	CacheDir                                           string
	Verify                                             bool
	previous                                           map[string]stamp
	pullTargets                                        map[string]File
	Prepared                                           *Inventory
	Pull, Delete, DryRun, Overwrite, NoClobber, Mirror bool
	Revision, Base, Token                              string
	Exclude                                            func(string) bool
}

func missing(e error) bool { var a *base.APIError; return errors.As(e, &a) && a.StatusCode == 404 }

func (c *Client) checkCurrent(ctx context.Context, remote, base string) error {
	head, err := c.syncChanges(ctx, remote, base, "")
	if missing(err) {
		// A server without the changes route can still confirm the head.
		head, err = c.syncList(ctx, remote, "", "", 1)
	} else if err == nil && head.Revision == base && (head.Next != "" || len(head.Files) != 0 || len(head.Removed) != 0) {
		return Invalid
	}
	if err != nil {
		return err
	}
	if head.Revision != base {
		return errors.New("remote revision changed")
	}
	return nil
}

func (c *Client) Sync(ctx context.Context, local, remote string, o Options) (Plan, error) {
	var plan Plan
	if o.Paths || o.Mirror && (!o.Delete || o.Pull) || !Valid(remote) || local == "" || !o.Pull && o.Revision != "" {
		return plan, Invalid
	}
	o.CacheDir = safeCache(o.CacheDir, local)
	listed, localFiles, skipped, e := c.inventory(ctx, local, remote, &o)
	if o.changeDelta != nil {
		defer o.changeDelta.close()
	}
	if e != nil {
		return plan, e
	}
	plan.Skipped = skipped
	plan.Revision = listed.Revision
	if o.Base != "" && o.Base != listed.Revision {
		return plan, errors.New("remote revision changed")
	}
	if !o.checkBase && cachedMatch(o, localFiles, remote, listed) {
		return plan, nil
	}
	// A recursive delete of a parent would also remove excluded children.
	// Mirror intentionally replaces excluded remote paths during deployment.
	protected := map[string]bool{}
	if o.Exclude != nil && !o.Mirror {
		skip := o.Exclude
		o.Exclude = func(rel string) bool {
			for p := rel; p != "." && p != "/"; p = path.Dir(p) {
				if skip(p) {
					for dir := path.Dir(path.Join(remote, rel)); dir != remote && dir != "/"; dir = path.Dir(dir) {
						protected[dir] = true
					}
					return true
				}
			}
			return false
		}
	}
	remoteFiles := make(map[string]File, len(listed.Files)+1)
	// The root is a directory, as is any path with descendants. An
	// empty listing elsewhere can still mean a file or a missing path.
	if listed.Revision == "0" && remote == "/" && o.Pull && !o.Delete {
		// A new root is empty. It cannot authorize a destructive mirror.
		remoteFiles[remote] = File{Path: remote, Directory: true}
	} else if listed.Revision != "0" && (remote == "/" || len(listed.Files) > 0) {
		remoteFiles[remote] = File{Path: remote, Directory: true}
	} else if listed.Entry != nil {
		if listed.Entry.Path != remote || !validID(listed.Revision) {
			return plan, Invalid
		}
		remoteFiles[remote] = *listed.Entry
	} else if listed.Revision != "0" && !listed.Missing {
		// Cached listings and old servers can omit the path metadata.
		f, e := c.Stat(ctx, remote, listed.Revision)
		if e == nil {
			remoteFiles[remote] = f
		} else if !missing(e) {
			return plan, e
		}
	}
	if o.Pull && len(remoteFiles) == 0 {
		return plan, fs.ErrNotExist
	}
	if o.Pull && o.NoClobber && o.Exclude == nil && !o.DryRun && !o.Verify && !o.CASCache && !o.Delete {
		if f := remoteFiles[remote]; !f.Directory && f.Symlink == "" {
			return c.CheckoutFile(ctx, f, listed.Revision, local, false)
		}
	}
	for _, f := range listed.Files {
		if !Valid(f.Path) || !Under(f.Path, remote) {
			return plan, Invalid
		}
		rel := strings.TrimPrefix(strings.TrimPrefix(f.Path, remote), "/")
		if o.Mirror || o.Exclude == nil || !o.Exclude(rel) {
			remoteFiles[f.Path] = f
		}
	}
	if inv := o.Prepared; inv != nil {
		if inv.local != local || inv.remote != remote || o.Pull {
			return plan, Invalid
		}
		localFiles = inv.items
		plan.Skipped = inv.Skipped
	} else if localFiles == nil {
		// On Linux rename changes ctime and invalidates the saved stamp.
		// Windows keeps the stamp and the original scan allocation.
		if o.Pull && runtime.GOOS == "linux" {
			o.pullTargets = remoteFiles
		}
		// On a new root no remote digest can affect file selection.
		// Hash small files in the same pass as ZIP compression.
		o.chunkCandidate = listed.Revision == "0" || o.Overwrite
		o.pipeline = !o.ReuseFiles && listed.Revision == "0" && len(remoteFiles) == 0 && !o.Pull && !o.DryRun && o.ScanWorkers == 0
		localFiles, skipped, e = inspect(ctx, local, remote, o)
		plan.Skipped = skipped
	}
	if e != nil {
		if !o.Pull || !errors.Is(e, fs.ErrNotExist) {
			return plan, e
		}
		if _, err := os.Lstat(local); !errors.Is(err, fs.ErrNotExist) {
			return plan, e
		}
	}
	var changed, remove []string
	compare := func(v, old File, exists bool) error {
		if exists && o.NoClobber && !v.Directory {
			return fs.ErrExist
		}
		if exists && old.Directory != v.Directory && (!o.Overwrite || o.Pull) {
			return errors.New("file and directory conflict")
		}
		// Verification records provenance, not a change to file contents.
		old.Verification = v.Verification
		if !exists || v != old || o.Overwrite {
			changed = append(changed, v.Path)
			plan.Bytes += v.Size
		}
		return nil
	}
	for k, v := range localFiles {
		r, ok := remoteFiles[k]
		if o.Pull {
			if !ok {
				if o.Delete && !protected[k] {
					remove = append(remove, k)
				}
				continue
			}
			e = compare(r, v.File, true)
		} else {
			e = compare(v.File, r, ok)
		}
		if e != nil {
			return plan, e
		}
	}
	if o.Pull || o.Delete || o.Overwrite {
		for k, r := range remoteFiles {
			if _, ok := localFiles[k]; ok {
				continue
			}
			if o.Pull {
				changed = append(changed, k)
				plan.Bytes += r.Size
			} else if !protected[k] {
				remove = append(remove, k)
			}
		}
	}
	slices.Sort(changed)
	slices.Sort(remove)
	plan.Added = len(changed)
	plan.Removed = len(remove)
	// Check known ticket uploads before encoding any packs. A small
	// edit may still use the atomic base check on PATCH.
	if o.checkBase && (len(changed) == 0 || len(remove) != 0 || plan.Bytes > SmallFile || len(changed) > MaxEntries) {
		if err := c.checkCurrent(ctx, remote, o.Base); err != nil {
			return Plan{}, err
		}
		o.checkBase = false
	}
	if len(changed)+len(remove) == 0 {
		if !sameIndex(o, localFiles, listed) {
			c.remember(local, remote, o, localFiles, listed)
		}
		return plan, nil
	}
	if o.DryRun && o.Pull {
		return plan, nil
	}
	if o.Pull {
		if o.CacheDir != "" && localFiles == nil {
			localFiles = make(map[string]*item, len(remoteFiles))
		}
		e = c.pull(ctx, local, remote, plan.Revision, remoteFiles, changed, remove, &plan, o, localFiles)
		if e == nil && o.CacheDir != "" {
			for _, k := range remove {
				delete(localFiles, k)
			}
			c.remember(local, remote, o, localFiles, listed)
		}
		return plan, e
	}
	if o.ReuseFiles {
		o.reuseSource = remoteFiles
	}
	result, err := c.push(ctx, local, remote, o, localFiles, changed, remove, plan)
	if err == nil && !o.DryRun && o.CacheDir != "" {
		if o.Mirror || o.Exclude == nil {
			// A strict push already knows the committed tree. Keep remote-only
			// rows on merge so the next sync need not read back our own diff.
			files := listed.Files[:0]
			if !o.Delete && !o.Overwrite {
				for _, f := range listed.Files {
					if localFiles[f.Path] == nil {
						files = append(files, f)
					}
				}
			}
			listed = Listing{Revision: result.Revision, Files: slices.Grow(files, max(0, len(localFiles)-1))}
			for k, v := range localFiles {
				if k != remote {
					f := v.File
					// A locally synthesized listing cannot attest the verification
					// mode of multipart or chunked data. Do not use it as a copy source.
					if len(v.partHashes) > 1 || v.chunkUpload(&o) || remoteFiles[k].Verification != "" {
						f.Verification = "unknown"
					}
					listed.Files = append(listed.Files, f)
				}
			}
		}
		c.remember(local, remote, o, localFiles, listed)
	}
	return result, err
}
func (v *item) chunkUpload(o *Options) bool {
	return o.ChunkFiles && v.local != "" && v.Size > SmallFile && v.Size <= MaxChunkFile
}

func (c *Client) push(ctx context.Context, local, remote string, o Options, src map[string]*item, changed, remove []string, plan Plan) (Plan, error) {
	req := Upload{Paths: o.Paths, Reuse: true, Operation: Operation{Path: remote, Base: plan.Revision, Token: o.Token, Overwrite: o.Overwrite}, Remove: remove}
	if req.Token == "" {
		req.Token = Token()
	}
	if o.Overwrite {
		req.Remove = nil
	}
	var index map[string]FileCopy
	if o.ReuseFiles {
		index = fileIndex(o.reuseSource, remote, changed, src)
	}
	// All encoded packs remain live until the ticket is ready. Share one
	// buffer budget between chunked files and small-file ZIPs.
	budget := int64(32 << 20)
	var chunkPacks []chunkPack
	defer func() {
		for i := range chunkPacks {
			chunkPacks[i].cleanup()
		}
	}()
	var chunkItems []item
	small := make([]item, 0, min(len(changed), MaxEntries))
	for _, name := range changed {
		v := src[name]
		if v.Directory {
			req.Dirs = append(req.Dirs, name)
			continue
		}
		if v.Symlink != "" {
			req.FileCount++
			req.Symlinks = append(req.Symlinks, Symlink{Path: name, Target: v.Symlink})
			continue
		}
		req.FileCount++
		if name == remote {
			req.Single = true
		}
		if index != nil && name != remote && v.Digest != "" && len(req.Copies) < MaxCopies {
			if copy, ok := index[v.Digest]; ok && copy.From != "" {
				copy.Path = name
				copy.Executable = v.Executable
				req.Copies = append(req.Copies, copy)
				plan.Reused++
				continue
			}
			// A trusted writer may have supplied a digest the server
			// has not checked. Only advertise fully verified ticket sources.
			if _, ok := index[v.Digest]; ok && !v.chunkUpload(&o) && (v.Size <= SmallFile || v.Size <= v.partSize) {
				index[v.Digest] = FileCopy{From: name, Digest: v.Digest, Uploaded: true}
			}
		}
		if v.Size <= SmallFile {
			small = append(small, *v)
			continue
		}
		if v.chunkUpload(&o) {
			chunkItems = append(chunkItems, *v)
			continue
		}
		plan.Blobs += int((v.Size + v.partSize - 1) / v.partSize)
		if plan.Blobs > MaxParts {
			return plan, TooLarge
		}
		if !o.DryRun {
			split(&req, *v)
		}
	}
	blobs := plan.Blobs
	if len(chunkItems) > 0 && !o.DryRun {
		tempDir := sdkTempDir(o.CacheDir)
		for _, v := range chunkItems {
			var cpPlan chunkedPlan
			if v.chunks != nil {
				cpPlan = *v.chunks
			} else {
				var err error
				cpPlan, err = chunkPlan(ctx, v.local)
				if err != nil {
					return plan, err
				}
			}
			if cpPlan.size != v.Size || cpPlan.digest != v.Digest {
				return plan, errors.New("source changed during chunking")
			}
			known := map[string]bool{}
			if plan.Revision != "" && plan.Revision != "0" && len(cpPlan.hashes) > 0 {
				resp, err := c.KnownChunks(ctx, ChunkQuery{Base: plan.Revision, Path: v.Path, Hashes: cpPlan.hashes})
				if err != nil {
					return plan, err
				}
				for _, h := range resp.Known {
					known[h] = true
				}
			}
			cf, packs, err := buildChunkFile(ctx, v.local, v.File, cpPlan, known, len(req.Parts), tempDir, budget)
			if err != nil {
				return plan, err
			}
			for _, cp := range packs {
				req.Parts = append(req.Parts, cp.part)
				chunkPacks = append(chunkPacks, cp)
				budget -= int64(len(cp.data))
				plan.Blobs++
			}
			req.Chunked = append(req.Chunked, cf)
		}
		if len(req.Parts) > MaxParts {
			return plan, TooLarge
		}
	}
	var groups [][]item
	var cached []packBuffer
	for len(small) > 0 {
		n := 0
		var total int64
		for n < len(small) && n < MaxEntries && total+small[n].Size+int64(len(small[n].Path))*2+512 <= PackLimit-1<<20 {
			total += small[n].Size + int64(len(small[n].Path))*2 + 512
			n++
		}
		if n == 0 {
			return plan, Invalid
		}
		group := small[:n]
		small = small[n:]
		groups = append(groups, group)
		if o.DryRun {
			continue
		}
		// Charge the encoded bytes. A large source tree can still fit
		// after compression. Overflow falls back to the verified second pass.
		buf := packBuffer{left: budget}
		pipeline := o.pipeline && slices.ContainsFunc(group, func(v item) bool { return v.Digest == "" })
		p, e := encodePack(ctx, remote, group, &buf, pipeline)
		if e != nil {
			return plan, e
		}
		if pipeline && o.CacheDir != "" {
			for i := range group {
				v := &group[i]
				src[v.Path].Digest = v.Digest
			}
		}
		if buf.chunks != nil {
			budget = buf.left
		}
		cached = append(cached, buf)
		req.Parts = append(req.Parts, p)
	}
	if plan.Blobs+len(groups) > MaxParts {
		return plan, TooLarge
	}
	plan.Packs = len(groups)
	if o.DryRun {
		return plan, nil
	}
	// A strict merge of one small ZIP needs no ticket or storage readback.
	// Keep caller-supplied keys on their original receipt format. Captures
	// also need the original ticket to replay a lost commit response.
	merge := len(groups) == 1 && len(remove) == 0 && !req.Single && !req.Overwrite && !req.Paths &&
		o.Token == "" && o.pending == nil && cached[0].chunks != nil && plan.Bytes <= SmallFile &&
		canMergeZIP(req, o, changed, len(groups[0]))
	if merge && req.Base != "0" && req.Parts[0].Size > 64<<10 {
		// A named edit can skip the initial listing. Check support before
		// moving a ticket-sized edit to a verified PATCH on this client.
		if c.verifiedEdits.Load() == 0 {
			if _, err := c.syncPage(ctx, remote, "", "", 1, nil); err != nil {
				return plan, err
			}
		}
		merge = c.verifiedEdits.Load() == 1
	}
	if merge {
		rev, err := c.mergePack(ctx, remote, req.Base, req.Token, cached[0], req.Parts[0])
		if err == nil {
			plan.Sent, plan.Revision = req.Parts[0].Size, rev.ID
			return plan, nil
		}
		// Only fall back when the server explicitly rejects PATCH.
		var failure *base.APIError
		if !errors.As(err, &failure) || failure.StatusCode != http.StatusMethodNotAllowed && failure.StatusCode != http.StatusNotImplemented {
			return plan, err
		}
	}
	if o.checkBase {
		if err := c.checkCurrent(ctx, remote, o.Base); err != nil {
			return Plan{}, err
		}
	}
	var journal *progress
	ticket, journal, e := c.start(ctx, req, o, local)
	if e != nil {
		return plan, e
	}
	plan.Sent, e = c.sendFilesWithChunks(ctx, ticket, req, src, journal, o.Workers, groups, cached, chunkPacks, "uploads")
	if e != nil {
		return plan, e
	}
	receipt := journal.completion(ticket, req.Parts[:blobs], src)
	if o.pending != nil {
		*o.pending = pendingCommit{id: ticket.ID, receipt: receipt, plan: plan}
	}
	rev, e := c.CommitWith(ctx, ticket.ID, receipt)
	if e == nil && journal.file != "" {
		_ = os.Remove(journal.file)
	}
	if e == nil {
		plan.Revision = rev.ID
	}
	return plan, e
}

func canMergeZIP(req Upload, o Options, changed []string, packed int) bool {
	if validID(req.Base) {
		return packed == len(changed) && req.Parts[0].Size <= 256<<10
	}
	// On a new root, the ZIP creates the destination and all parents.
	// Keep explicit empty directories and non-file operations on tickets.
	if req.Base != "0" || !o.verifiedZIP || o.Prepared != nil || req.Parts[0].Size > SmallFile ||
		len(req.Dirs) == 0 || req.Dirs[0] != req.Path || packed+len(req.Dirs) != len(changed) {
		return false
	}
	for _, dir := range req.Dirs[1:] {
		prefix := dir + "/"
		i, _ := slices.BinarySearch(changed, prefix)
		if i == len(changed) || !strings.HasPrefix(changed[i], prefix) {
			return false
		}
	}
	return true
}

func split(req *Upload, v item) {
	if v.Size <= v.partSize {
		req.Parts = append(req.Parts, Part{Kind: "blob", Size: v.Size, Digest: v.Digest, File: &v.File})
		return
	}
	for i, d := range v.partHashes {
		n := min(v.partSize, v.Size-int64(i)*v.partSize)
		req.Parts = append(req.Parts, Part{Kind: "blob", Size: n, Digest: d, File: &v.File})
	}
}
