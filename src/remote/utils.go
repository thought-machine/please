package remote

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	iofs "io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bazelbuild/remote-apis-sdks/go/pkg/digest"
	"github.com/bazelbuild/remote-apis-sdks/go/pkg/uploadinfo"
	pb "github.com/bazelbuild/remote-apis/build/bazel/remote/execution/v2"
	"github.com/bazelbuild/remote-apis/build/bazel/semver"
	"github.com/golang-jwt/jwt/v5"
	grpc_prometheus "github.com/grpc-ecosystem/go-grpc-prometheus"
	rpcstatus "google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/thought-machine/please/src/core"
	"github.com/thought-machine/please/src/fs"
	"github.com/thought-machine/please/src/metrics"
	remotefs "github.com/thought-machine/please/src/remote/fs"
	"github.com/thought-machine/please/src/version"
)

var downloadErrors = metrics.NewCounterVec(
	"remote",
	"tree_digest_download_errors_total",
	"Number of times the an error has been seen during a tree digest download",
	[]string{"ci"},
)

// xattrName is the name we use to record attributes on files.
const xattrName = "user.plz_hash_remote"

// nodeXattrName is the name we use to record the digests of individual outputs of filegroups that we download.
const nodeXattrName = "user.plz_hash_remote_node"

// sum calculates a checksum for a byte slice.
func (c *Client) sum(b []byte) []byte {
	h := c.state.PathHasher.NewHash()
	h.Write(b)
	return h.Sum(nil)
}

// targetOutputs returns the outputs for a previously executed target.
// If it has not been executed this returns nil.
func (c *Client) targetOutputs(label core.BuildLabel) *pb.Directory {
	c.outputMutex.RLock()
	defer c.outputMutex.RUnlock()
	return c.outputs[label]
}

// setOutputs sets the outputs for the target, so we can refer to them later by build label from dependent rules. We
// also save the full Tree proto for subrepos, so we can parse and build subrepo targets without downloading the
// sources.
func (c *Client) setOutputs(target *core.BuildTarget, arTree *pb.Tree) error {
	c.outputMutex.Lock()
	defer c.outputMutex.Unlock()

	var outputTree *pb.Tree
	if len(target.OutputDirectories) == 0 {
		outputTree = arTree
	} else {
		o := &pb.Directory{
			Files:          arTree.Root.Files,
			Symlinks:       arTree.Root.Symlinks,
			NodeProperties: arTree.Root.NodeProperties,
			Directories:    make([]*pb.DirectoryNode, 0, len(arTree.Root.Directories)),
		}
		// A filesystem representing the output tree of the action result
		actionResultFS := remotefs.New(c.remoteFSClient, arTree, ".")

		// The action result will contain the raw outputs in their original places. We need to move outputs within
		// `output_dirs` to the output root.
		for _, dirNode := range arTree.Root.Directories {
			if outDir := maybeGetOutDir(dirNode.Name, target.OutputDirectories); outDir != "" {
				// Make sure we add all the outputs to the target
				if err := c.setOutputDirectoryOuts(target, actionResultFS, outDir); err != nil {
					return err
				}

				// Now flatten the contents of the directory into the action result root
				dir := actionResultFS.Dir(digest.NewFromProtoUnvalidated(dirNode.Digest))
				o.Directories = append(o.Directories, dir.Directories...)
				o.Files = append(o.Files, dir.Files...)
				o.Symlinks = append(o.Symlinks, dir.Symlinks...)
			} else {
				o.Directories = append(o.Directories, dirNode)
			}
		}

		outputTree = &pb.Tree{
			Root:     o,
			Children: arTree.Children,
		}
	}

	if target.IsSubrepo {
		c.subrepoTrees[target.Label] = outputTree
	}
	c.outputs[target.Label] = outputTree.Root
	return nil
}

func (c *Client) setOutputsFromMetadata(target *core.BuildTarget, md *core.BuildMetadata) {
	tree := new(pb.Tree)
	if err := proto.Unmarshal(md.RemoteOutputs, tree); err != nil || tree.Root == nil {
		// Something has gone very wrong here if we hit this line, as we should have already checked the proto is valid.
		// tree.Root should never be nil either, but if it is, we will set a nil entry in the outputs map, which will be
		// really hard to debug.
		log.Fatalf("%v: failed to unmarshal output pb.Tree from action metadata: %v", target.Label, err)
	}
	c.setOutputs(target, tree)
}

// outputTree returns a tree representing the outputs of an action result
func (c *Client) outputTree(target *core.BuildTarget, ar *pb.ActionResult) (*pb.Tree, error) {
	o := &pb.Tree{
		Root: &pb.Directory{
			Files:       make([]*pb.FileNode, len(ar.OutputFiles)),
			Directories: make([]*pb.DirectoryNode, 0, len(ar.OutputDirectories)),
		},
	}
	// N.B. At this point the various things we stick into this Directory proto can be in
	//      subdirectories. This is not how a Directory proto is meant to work but it makes things
	//      a lot easier for us to handle (since it is impossible to merge two DirectoryNode protos
	//      without downloading their respective Directory protos). Later on we sort this out in
	//      uploadInputDir.
	for i, f := range ar.OutputFiles {
		o.Root.Files[i] = &pb.FileNode{
			Name:         target.GetRealOutput(f.Path),
			Digest:       f.Digest,
			IsExecutable: f.IsExecutable,
		}
	}
	for _, d := range ar.OutputDirectories {
		tree := &pb.Tree{}
		if _, err := c.client.ReadProto(context.Background(), digest.NewFromProtoUnvalidated(d.TreeDigest), tree); err != nil {
			downloadErrors.WithLabelValues(metrics.CILabel).Inc()
			return nil, wrap(err, "Downloading tree digest for %s [%s]", d.Path, d.TreeDigest.Hash)
		}
		o.Children = append(o.Children, append(tree.Children, tree.Root)...)
		o.Root.Directories = append(o.Root.Directories, &pb.DirectoryNode{
			Name:   target.GetRealOutput(d.Path),
			Digest: c.digestMessage(tree.Root),
		})
	}
	symlinks := outputSymlinks(ar)
	o.Root.Symlinks = make([]*pb.SymlinkNode, len(symlinks))
	for i, s := range symlinks {
		o.Root.Symlinks[i] = &pb.SymlinkNode{
			Name:   target.GetRealOutput(s.Path),
			Target: s.Target,
		}
	}
	return o, nil
}

// outputSymlinks returns all the output symlinks from an action result.
// Since REAPI 2.1, servers populate output_symlinks when the Command uses output_paths (which we
// always do). Servers that also want to be compatible with 2.0 populate the deprecated per-type
// fields as well, and older servers only populate those.
func outputSymlinks(ar *pb.ActionResult) []*pb.OutputSymlink {
	if len(ar.OutputSymlinks) > 0 {
		return ar.OutputSymlinks
	}
	return slices.Concat(ar.OutputFileSymlinks, ar.OutputDirectorySymlinks)
}

// sdkActionResult returns a version of the given action result suitable for passing to the SDK.
// The SDK only understands the deprecated symlink fields, so if the server populated only
// output_symlinks we copy them over, otherwise the SDK silently ignores them.
func sdkActionResult(ar *pb.ActionResult) *pb.ActionResult {
	if len(ar.OutputSymlinks) == 0 || len(ar.OutputFileSymlinks) > 0 || len(ar.OutputDirectorySymlinks) > 0 {
		return ar
	}
	ar = proto.Clone(ar).(*pb.ActionResult)
	// The SDK treats both deprecated fields the same, so there's no need to separate them out.
	ar.OutputFileSymlinks = ar.OutputSymlinks
	return ar
}

// setOutputDirectoryOuts sets the output on the target based on the outputs in the action result
func (c *Client) setOutputDirectoryOuts(target *core.BuildTarget, actionResultFS *remotefs.CASFileSystem, outDir core.OutputDirectory) error {
	outDirFS := actionResultFS.ChangeDir(outDir.Dir())
	if outDir.ShouldAddFiles() {
		err := iofs.WalkDir(outDirFS, ".", func(path string, d iofs.DirEntry, err error) error {
			if !d.IsDir() {
				target.AddOutput(path)
			}
			return nil
		})
		return err
	}

	entries, err := iofs.ReadDir(outDirFS, ".")
	if err != nil {
		return err
	}
	for _, e := range entries {
		target.AddOutput(e.Name())
	}
	return nil
}

// readDirectory reads a Directory proto from the CAS, caching it for future calls.
func (c *Client) readDirectory(dg *pb.Digest) (*pb.Directory, error) {
	if dir, present := c.directories.Load(dg.Hash); present {
		return dir.(*pb.Directory), nil
	}
	dir := &pb.Directory{}
	if _, err := c.client.ReadProto(context.Background(), digest.NewFromProtoUnvalidated(dg), dir); err != nil {
		return nil, err
	}
	c.directories.Store(dg.Hash, dir)
	return dir, nil
}

// maybeGetOutDir will get the output directory based on the directory provided. If there's no matching directory, this
// will return an empty string indicating that that action output was not an output directory.
func maybeGetOutDir(dir string, outDirs []core.OutputDirectory) core.OutputDirectory {
	for _, outDir := range outDirs {
		if dir == outDir.Dir() {
			return outDir
		}
	}
	return ""
}

// digestMessage calculates the digest of a protobuf in SHA-256 mode.
func (c *Client) digestMessage(msg proto.Message) *pb.Digest {
	// Can't use NewFromMessage because remote-apis-sdks is still using the older interface.
	blob, _ := proto.Marshal(msg)
	return digest.NewFromBlob(blob).ToProto()
}

// wrapActionErr wraps an error with information about the action related to it.
func (c *Client) wrapActionErr(err error, actionDigest *pb.Digest) error {
	if err == nil || c.state.Config.Remote.DisplayURL == "" {
		return err
	}
	return wrap(err, "Action URL: %s/action/%s/%s/%d/\n", c.state.Config.Remote.DisplayURL, c.state.Config.Remote.Instance, actionDigest.Hash, actionDigest.SizeBytes)
}

// actionURL returns a URL to the browser for a remote action, if the display URL is configured.
// If prefix is true then it is surrounded by "(action: %s)".
func (c *Client) actionURL(digest *pb.Digest, prefix bool) string {
	if c.state.Config.Remote.DisplayURL == "" {
		return ""
	}
	s := fmt.Sprintf("%s/action/%s/%s/%d/", c.state.Config.Remote.DisplayURL, c.state.Config.Remote.Instance, digest.Hash, digest.SizeBytes)
	if prefix {
		s = " (action: " + s + ")"
	}
	return s
}

// locallyCacheResults stores the actionresult for an action in the local (usually dir) cache.
func (c *Client) locallyCacheResults(target *core.BuildTarget, dg *pb.Digest, metadata *core.BuildMetadata) {
	if c.state.Cache == nil {
		return
	}

	if err := c.mdStore.storeMetadata(dg.Hash, metadata); err != nil {
		log.Warningf("Failed to store build metadata for target %s: %v", target.Label, err)
	}
}

// retrieveLocalResults retrieves locally cached results for a target if possible.
// Note that this does not handle any file data, only the actionresult metadata.
func (c *Client) retrieveLocalResults(target *core.BuildTarget, digest *pb.Digest) (*core.BuildMetadata, *pb.ActionResult) {
	if c.state.Cache != nil {
		metadata, err := c.mdStore.retrieveMetadata(digest.Hash)
		if err != nil {
			log.Warningf("Failed to retrieve stored metadata for target %s, %v", target.Label, err)
		}
		if metadata != nil && len(metadata.RemoteAction) > 0 {
			ar := &pb.ActionResult{}
			outputs := &pb.Tree{}
			if err := proto.Unmarshal(metadata.RemoteAction, ar); err != nil {
				return nil, nil
			}
			if err := proto.Unmarshal(metadata.RemoteOutputs, outputs); err != nil {
				return nil, nil
			}

			if outputs.Root == nil {
				return nil, nil
			}

			return metadata, ar
		}
	}
	return nil, nil
}

// outputsExist returns true if the outputs for this target exist and are up to date.
func (c *Client) outputsExist(target *core.BuildTarget, digest *pb.Digest) bool {
	hash, _ := hex.DecodeString(digest.Hash)
	for _, out := range target.FullOutputs(c.state.Graph) {
		if !bytes.Equal(hash, fs.ReadAttr(out, xattrName, c.state.XattrsSupported)) {
			return false
		}
	}
	return true
}

// recordAttrs sets the xattrs on output files which we will use in outputsExist in future runs.
func (c *Client) recordAttrs(target *core.BuildTarget, digest *pb.Digest) {
	hash, _ := hex.DecodeString(digest.Hash)
	for _, out := range target.FullOutputs(c.state.Graph) {
		fs.RecordAttr(out, hash, xattrName, c.state.XattrsSupported)
	}
}

// mustMarshal encodes a message to a binary string.
func mustMarshal(msg proto.Message) []byte {
	b, err := proto.Marshal(msg)
	if err != nil {
		// Not really sure if there is a valid possibility to bring us here (given that
		// the messages in question have no required fields) so assume it won't happen :)
		log.Fatalf("Failed to marshal message: %s", err)
	}
	return b
}

// negotiateAPIVersion picks the highest API version that both we and the server support.
// If the server supports none of our versions, but does support one it considers deprecated, we
// use that and return true for the second return value.
// This follows the same logic as Bazel does.
func negotiateAPIVersion(caps *pb.ServerCapabilities) (*semver.SemVer, bool, error) {
	if v := highestCommonVersion(caps.LowApiVersion, caps.HighApiVersion); v != nil {
		return v, false, nil
	} else if caps.DeprecatedApiVersion != nil {
		if v := highestCommonVersion(caps.DeprecatedApiVersion, caps.HighApiVersion); v != nil {
			return v, true, nil
		}
	}
	return nil, false, fmt.Errorf("Unsupported API version; we support %s - %s but server only supports %s - %s", printVer(&lowAPIVersion), printVer(&highAPIVersion), printVer(caps.LowApiVersion), printVer(caps.HighApiVersion))
}

// highestCommonVersion returns the highest version in the overlap between our supported
// versions and the given range, or nil if they don't overlap.
func highestCommonVersion(low, high *semver.SemVer) *semver.SemVer {
	if lessThan(low, &lowAPIVersion) {
		low = &lowAPIVersion
	}
	if lessThan(&highAPIVersion, high) {
		high = &highAPIVersion
	}
	if lessThan(high, low) {
		return nil
	}
	return high
}

// lessThan returns true if the given semver instance is less than another one.
// Either may be nil, which is treated as 0.0.0.
func lessThan(a, b *semver.SemVer) bool {
	if a.GetMajor() < b.GetMajor() {
		return true
	} else if a.GetMajor() > b.GetMajor() {
		return false
	} else if a.GetMinor() < b.GetMinor() {
		return true
	} else if a.GetMinor() > b.GetMinor() {
		return false
	} else if a.GetPatch() < b.GetPatch() {
		return true
	} else if a.GetPatch() > b.GetPatch() {
		return false
	}
	return a.GetPrerelease() < b.GetPrerelease()
}

// printVer pretty-prints a semver message.
// The default stringing of them is so bad as to be completely unreadable.
func printVer(v *semver.SemVer) string {
	msg := fmt.Sprintf("%d.%d.%d", v.GetMajor(), v.GetMinor(), v.GetPatch())
	if v.GetPrerelease() != "" {
		msg += "-" + v.GetPrerelease()
	}
	return msg
}

// IsNotFound returns true if a given error is a "not found" error (which may be treated
// differently, for example if trying to retrieve artifacts that may not be there).
func IsNotFound(err error) bool {
	return status.Code(err) == codes.NotFound
}

// hasChild returns true if a Directory has a child directory by the given name.
func hasChild(dir *pb.Directory, child string) bool {
	for _, d := range dir.Directories {
		if d.Name == child {
			return true
		}
	}
	return false
}

// convertError converts a single google.rpc.Status message into a Go error
func convertError(err *rpcstatus.Status) error {
	if err.Code == int32(codes.OK) {
		return nil
	}

	if err.Code == int32(codes.DeadlineExceeded) {
		return context.DeadlineExceeded
	}

	msg := status.ErrorProto(err)
	for _, detail := range err.Details {
		msg = fmt.Errorf("%s %s", msg, detail.Value)
	}
	return msg
}

// wrap wraps a grpc error in an additional description, but retains its code.
func wrap(err error, msg string, args ...interface{}) error {
	s, ok := status.FromError(err)
	if !ok {
		return fmt.Errorf(fmt.Sprintf(msg, args...) + ": " + err.Error()) //nolint:govet
	}
	return status.Errorf(s.Code(), fmt.Sprintf(msg, args...)+": "+s.Message()) //nolint:govet
}

// timeout returns either a build or test timeout from a target.
func timeout(target *core.BuildTarget, test bool) time.Duration {
	if test {
		return target.Test.Timeout
	}
	return target.BuildTimeout
}

// A dirBuilder is for helping build up a tree of Directory protos.
//
// This is pretty awkward; we need to recursively build a whole set of directories
// which does not match up to how we represent it (which is a series of files, with
// no corresponding directories, that are not usefully ordered for this purpose).
// We also need to handle the case of existing targets where we already know the
// directory structure but may not have the files physically on disk.
type dirBuilder struct {
	c    *Client
	root *pb.Directory
	dirs map[string]*pb.Directory
	// The digests we've calculated for directories in dirs, so we can tell them apart from directories
	// that were added by digest if we're built more than once.
	digests map[string]string
}

func newDirBuilder(c *Client) *dirBuilder {
	root := &pb.Directory{}
	return &dirBuilder{
		dirs: map[string]*pb.Directory{
			".": root, // Ensure the root is in there
			"":  root, // Some things might try to name it this way
		},
		digests: map[string]string{},
		root:    root,
		c:       c,
	}
}

// Dir ensures the given directory exists, and constructs any necessary parents.
func (b *dirBuilder) Dir(name string) *pb.Directory {
	return b.dir(name, "")
}

func (b *dirBuilder) dir(dir, child string) *pb.Directory {
	if dir == "." || dir == "/" {
		return b.root
	}
	dir = strings.TrimSuffix(dir, "/")
	d, present := b.dirs[dir]
	if !present {
		d = &pb.Directory{}
		b.dirs[dir] = d
		dir, base := filepath.Split(dir)
		b.dir(dir, base)
	}
	// TODO(peterebden): The linear scan in hasChild is a bit suboptimal, we should
	//                   really use the dirs map to determine this.
	if child != "" && !hasChild(d, child) {
		d.Directories = append(d.Directories, &pb.DirectoryNode{Name: child})
	}
	return d
}

// Build "builds" the directory. It calculates the digests of all the items in the directory tree, and returns the root
// directory. If ch is non-nil, it will upload the directory protos to ch. Build doesn't upload any of the actual files
// in the directory tree, just the protos.
//
// Directories with the same name (e.g. output directories of two dependencies in the same package, or one
// alongside individual output files under the same directory) are merged together, which may require reading
// their Directory protos from the remote.
func (b *dirBuilder) Build(ch chan<- *uploadinfo.Entry) (*pb.Directory, error) {
	// Upload the directory structure
	if _, err := b.walk(".", ch); err != nil {
		return nil, err
	}
	return b.root, nil
}

// Node returns the file, directory or symlink corresponding to the given path (or nil for all if not found)
func (b *dirBuilder) Node(name string) (*pb.DirectoryNode, *pb.FileNode, *pb.SymlinkNode) {
	return findNode(b.Dir(filepath.Dir(name)), filepath.Base(name))
}

// Walk walks the directory tree calculating the digest. If ch is non-nil, it will also upload the direcory protos.
// Walk does not upload the actual files in the tree, just the tree structure.
func (b *dirBuilder) walk(name string, ch chan<- *uploadinfo.Entry) (*pb.Digest, error) {
	dir := b.dirs[name]
	if err := b.mergeDirs(name, dir); err != nil {
		return nil, err
	}
	for _, d := range dir.Directories {
		if d.Digest == nil { // It's not nil if it was added by digest (e.g. the output of another target)
			dg, err := b.walk(filepath.Join(name, d.Name), ch)
			if err != nil {
				return nil, err
			}
			d.Digest = dg
		}
	}
	// The protocol requires that these are sorted into lexicographic order. Not all servers
	// necessarily care, but some do, and we should be compliant.
	// Ensure there are not duplicates in these slices.
	dir.Files = sortUnique(dir.Files, (*pb.FileNode).GetName)
	dir.Directories = sortUnique(dir.Directories, (*pb.DirectoryNode).GetName)
	dir.Symlinks = sortUnique(dir.Symlinks, (*pb.SymlinkNode).GetName)

	entry, _ := uploadinfo.EntryFromProto(dir)
	if ch != nil {
		ch <- entry
	}
	b.digests[name] = entry.Digest.Hash
	return entry.Digest.ToProto(), nil
}

// mergeDirs ensures that each subdirectory of the given directory appears only once in it.
// A subdirectory needs merging if it's been added more than once with different digests, or if it was added by
// digest and also has contents added to it in the builder (e.g. via Dir). In that case its contents are expanded
// into the builder, and it's replaced by a single entry whose digest will be calculated when it's walked.
func (b *dirBuilder) mergeDirs(name string, dir *pb.Directory) error {
	byName := make(map[string][]*pb.DirectoryNode, len(dir.Directories))
	for _, d := range dir.Directories {
		byName[d.Name] = append(byName[d.Name], d)
	}
	if len(byName) == len(dir.Directories) && !b.hasExpandedDigestNodes(name, dir) {
		return nil // Nothing to do; this is by far the most common case.
	}
	dirs := make([]*pb.DirectoryNode, 0, len(byName))
	for _, d := range dir.Directories {
		nodes, present := byName[d.Name]
		if !present {
			continue // Already handled this name
		}
		delete(byName, d.Name)
		path := filepath.Join(name, d.Name)
		digests := b.unbuiltDigests(path, nodes)
		_, inBuilder := b.dirs[path]
		if len(digests) == 0 || (len(digests) == 1 && !inBuilder) {
			dirs = append(dirs, nodes[0]) // Either entirely the builder's own, or one directory added multiple times
			continue
		}
		sub, present := b.dirs[path]
		if !present {
			sub = &pb.Directory{}
			b.dirs[path] = sub
		}
		for _, dg := range digests {
			contents, err := b.c.readDirectory(dg)
			if err != nil {
				return fmt.Errorf("failed to read directory %s for merging: %w", path, err)
			}
			// Any subdirectories of these that need further merging are handled when we walk sub.
			sub.Files = append(sub.Files, contents.Files...)
			sub.Directories = append(sub.Directories, contents.Directories...)
			sub.Symlinks = append(sub.Symlinks, contents.Symlinks...)
		}
		delete(b.digests, path) // Its contents have changed, so it'll need to be walked again
		dirs = append(dirs, &pb.DirectoryNode{Name: d.Name})
	}
	dir.Directories = dirs
	return nil
}

// hasExpandedDigestNodes returns true if any subdirectory of the given directory was added by digest but also has
// contents in the builder.
func (b *dirBuilder) hasExpandedDigestNodes(name string, dir *pb.Directory) bool {
	for _, d := range dir.Directories {
		path := filepath.Join(name, d.Name)
		if _, present := b.dirs[path]; present && d.Digest != nil && b.digests[path] != d.Digest.Hash {
			return true
		}
	}
	return false
}

// unbuiltDigests returns the distinct digests of the given nodes (which are all for the given path) that weren't
// calculated by this builder.
func (b *dirBuilder) unbuiltDigests(path string, nodes []*pb.DirectoryNode) []*pb.Digest {
	var digests []*pb.Digest
	for _, n := range nodes {
		if n.Digest == nil || n.Digest.Hash == b.digests[path] {
			continue
		} else if !slices.ContainsFunc(digests, func(dg *pb.Digest) bool { return dg.Hash == n.Digest.Hash }) {
			digests = append(digests, n.Digest)
		}
	}
	return digests
}

// sortUnique sorts the given nodes by name and removes any with duplicate names (keeping the first of each).
func sortUnique[T any](nodes []T, name func(T) string) []T {
	slices.SortStableFunc(nodes, func(a, b T) int { return strings.Compare(name(a), name(b)) })
	return slices.CompactFunc(nodes, func(a, b T) bool { return name(a) == name(b) })
}

// convertPlatform converts the platform entries from the config into a Platform proto.
func convertPlatform(properties []string) *pb.Platform {
	platform := &pb.Platform{}
	for _, p := range properties {
		if parts := strings.SplitN(p, "=", 2); len(parts) == 2 {
			platform.Properties = append(platform.Properties, &pb.Platform_Property{
				Name:  parts[0],
				Value: parts[1],
			})
		} else {
			log.Warning("Invalid platform property setting %s; will ignore", p)
		}
	}
	return platform
}

// targetPlatformProperties returns the platform properties for a target, including any global ones.
func (c *Client) targetPlatformProperties(target *core.BuildTarget) *pb.Platform {
	labels := target.PrefixedLabels("remote-platform-property:")
	if len(labels) == 0 {
		return c.platform
	}
	platform := convertPlatform(labels)
	platform.Properties = append(platform.Properties, c.platform.Properties...)
	return platform
}

// removeOutputs removes all outputs for a target.
func (c *Client) removeOutputs(target *core.BuildTarget) error {
	outDir := target.OutDir()
	for _, out := range target.Outputs(c.state.Graph) {
		if err := fs.RemoveAll(filepath.Join(outDir, out)); err != nil {
			return fmt.Errorf("Failed to remove output for %s: %s", target, err)
		}
	}
	return nil
}

// subresourceIntegrity returns a string corresponding to a target's hashes in the Subresource Integrity format.
func subresourceIntegrity(target *core.BuildTarget) string {
	ret := make([]string, len(target.Hashes))
	for i, h := range target.Hashes {
		ret[i] = reencodeSRI(target, h)
	}
	return strings.Join(ret, " ")
}

// reencodeSRI re-encodes a hash from the hex format we use to base64-encoded.
func reencodeSRI(target *core.BuildTarget, h string) string {
	if idx := strings.LastIndexByte(h, ':'); idx != -1 {
		h = h[idx+1:]
	}
	// TODO(peterebden): we should validate at parse time that these are sensible.
	b, _ := hex.DecodeString(h)
	h = base64.StdEncoding.EncodeToString(b)
	if len(b) == sha256.Size {
		return "sha256-" + h
	} else if len(b) == sha1.Size {
		return "sha1-" + h
	}
	log.Warning("Hash string of unknown type on %s: %s", target, h)
	return h
}

// dialOpts returns a set of dial options to apply based on the config.
func (c *Client) dialOpts() ([]grpc.DialOption, error) {
	opts := make([]grpc.DialOption, 4, 7)
	opts[0] = grpc.WithStatsHandler(c.stats)
	// Set an arbitrarily large (400MB) max message size so it isn't a limitation.
	opts[1] = grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(419430400))
	opts[2] = grpc.WithChainUnaryInterceptor(grpc_prometheus.UnaryClientInterceptor)
	opts[3] = grpc.WithChainStreamInterceptor(grpc_prometheus.StreamClientInterceptor)

	if len(c.state.Config.Remote.GRPCMetadata) != 0 {
		kv := make([]string, 0, 2*len(c.state.Config.Remote.GRPCMetadata))
		for _, entry := range c.state.Config.Remote.GRPCMetadata {
			key, value, ok := strings.Cut(entry, "=")
			if !ok || key == "" {
				return nil, fmt.Errorf("invalid remote.metadata entry %q, expected key=value", entry)
			}
			kv = append(kv, key, value)
		}
		opts = append(opts,
			grpc.WithChainUnaryInterceptor(func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, callOpts ...grpc.CallOption) error {
				return invoker(metadata.AppendToOutgoingContext(ctx, kv...), method, req, reply, cc, callOpts...)
			}),
			grpc.WithChainStreamInterceptor(func(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, callOpts ...grpc.CallOption) (grpc.ClientStream, error) {
				return streamer(metadata.AppendToOutgoingContext(ctx, kv...), desc, cc, method, callOpts...)
			}),
		)
	}

	if c.state.Config.Remote.AuthCommand != "" {
		return append(opts, grpc.WithPerRPCCredentials(&commandCredProvider{
			command: c.state.Config.Remote.AuthCommand,
		})), nil
	} else if c.state.Config.Remote.TokenFile == "" {
		return opts, nil
	}
	token, err := os.ReadFile(c.state.Config.Remote.TokenFile)
	if err != nil {
		return opts, fmt.Errorf("failed to load token from file: %s", err)
	}
	return append(opts, grpc.WithPerRPCCredentials(preSharedToken(string(token)))), nil
}

// outputHash returns an output hash for a target. If it has a single output it's the hash
// of that output, otherwise it's the hash of the whole thing.
// The special-casing is important to make remote_file hash properly (also so you can
// calculate it manually by sha256sum'ing the file).
func (c *Client) outputHash(ar *pb.ActionResult) string {
	if len(ar.OutputFiles) == 1 && len(ar.OutputDirectories) == 0 && len(outputSymlinks(ar)) == 0 {
		return ar.OutputFiles[0].Digest.Hash
	}
	return c.digestMessage(ar).Hash
}

// preSharedToken returns a gRPC credential provider for a pre-shared token.
func preSharedToken(token string) tokenCredProvider {
	return tokenCredProvider{
		"authorization": "Bearer " + strings.TrimSpace(token),
	}
}

type tokenCredProvider map[string]string

func (cred tokenCredProvider) GetRequestMetadata(ctx context.Context, _ ...string) (map[string]string, error) {
	return cred, nil
}

func (cred tokenCredProvider) RequireTransportSecurity() bool {
	return false // Allow these to be provided over an insecure channel; this facilitates e.g. service meshes like Istio.
}

// contextWithMetadata returns a context with metadata corresponding to the given build target.
func (c *Client) contextWithMetadata(target *core.BuildTarget) context.Context {
	const key = "build.bazel.remote.execution.v2.requestmetadata-bin" // as defined by the proto
	b, _ := proto.Marshal(&pb.RequestMetadata{
		ActionId:                target.Label.String(),
		CorrelatedInvocationsId: c.buildID,
		ToolDetails: &pb.ToolDetails{
			ToolName:    "please",
			ToolVersion: version.PleaseVersion,
		},
	})
	return metadata.NewOutgoingContext(context.Background(), metadata.Pairs(key, string(b)))
}

type commandCredProvider struct {
	command string    // the command to run
	token   string    // the token we last retrieved
	expiry  time.Time // expiry time of the last token
	lock    sync.Mutex
}

func (cred *commandCredProvider) GetRequestMetadata(ctx context.Context, _ ...string) (map[string]string, error) {
	token, err := cred.getToken(ctx)
	return map[string]string{
		"authorization": "Bearer " + token,
	}, err
}

// tokenExpiryMargin is taken off token expiry times to avoid any issues with time sync or network delay.
const tokenExpiryMargin = 20 * time.Second

func (cred *commandCredProvider) getToken(ctx context.Context) (string, error) {
	// Use the mutex to singleflight checking & getting a new token
	cred.lock.Lock()
	defer cred.lock.Unlock()
	if cred.expiry.After(time.Now()) {
		return cred.token, nil
	}
	log.Debug("Refreshing RPC auth token: %s", cred.command)
	out, err := exec.CommandContext(ctx, "bash", "--noprofile", "--norc", "-c", cred.command).Output()
	if err != nil {
		if eerr, ok := errors.AsType[*exec.ExitError](err); ok {
			return "", fmt.Errorf("%w: %s", eerr, string(eerr.Stderr))
		}
		return "", err
	}
	log.Debug("Refreshed RPC auth token")
	cred.token = strings.TrimSpace(string(out))

	claims := jwt.RegisteredClaims{}
	// ParseUnverified because we just want the expiry; we are not the ones who validate this token.
	if _, _, err := jwt.NewParser().ParseUnverified(cred.token, &claims); err == nil && claims.ExpiresAt != nil {
		cred.expiry = claims.ExpiresAt.Add(-tokenExpiryMargin)
	} else {
		// Assume this never expires
		cred.expiry = time.Date(3000, time.January, 1, 0, 0, 0, 0, time.UTC)
	}
	return cred.token, nil
}

func (cred *commandCredProvider) RequireTransportSecurity() bool {
	return false // Allow these to be provided over an insecure channel; this facilitates e.g. service meshes like Istio.
}
