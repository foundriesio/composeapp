package publish

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/containerd/platforms"
	"github.com/distribution/reference"
	"github.com/docker/distribution"
	"github.com/docker/distribution/manifest/manifestlist"
	"github.com/docker/distribution/manifest/ocischema"
	"github.com/docker/distribution/manifest/schema2"
	v1 "github.com/foundriesio/composeapp/pkg/compose/v1"
	"github.com/moby/go-archive"
	"github.com/moby/go-archive/compression"
	"gopkg.in/yaml.v3"
	"hash"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/compose-spec/compose-go/loader"
	"github.com/compose-spec/compose-go/types"
	"github.com/foundriesio/composeapp/internal"
	"github.com/moby/patternmatcher/ignorefile"
	"github.com/opencontainers/go-digest"
)

func loadProj(ctx context.Context, appName string, appDir string, file string, content []byte) (*types.Project, error) {
	env := make(map[string]string)
	for _, val := range os.Environ() {
		parts := strings.Split(val, "=")
		env[parts[0]] = parts[1]
	}

	var files []types.ConfigFile
	files = append(files, types.ConfigFile{Filename: file, Content: content})
	return loader.LoadWithContext(ctx, types.ConfigDetails{
		WorkingDir:  appDir,
		ConfigFiles: files,
		Environment: env,
	}, func(options *loader.Options) {
		options.SetProjectName(appName, true)
	})
}

// DoPublish pushes the app to the registry of target or, if outputDir is set,
// adds the app to the store at outputDir and pushes nothing.
// The app bundle is the content of appDir, with the pinned content of file as its docker-compose.yml.
// A relative file is resolved against the current directory, not appDir.
func DoPublish(ctx context.Context, appName string, appDir, file, target, digestFile string, dryRun bool, archList []string,
	pinnedImages map[string]digest.Digest, layersMetaFile string, createAppLayersManifest bool, outputDir string) error {
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	config, err := loader.ParseYAML(b)
	if err != nil {
		return err
	}

	proj, err := loadProj(ctx, appName, appDir, file, b)
	if err != nil {
		return err
	}

	fmt.Println("= Pinning service images...")
	svcs, ok := config["services"]
	if !ok {
		return errors.New("unable to find 'services' section of composetypes file")
	}
	images, err := NewImageReader(outputDir)
	if err != nil {
		return err
	}
	remoteImages, err := pinServiceImages(ctx, images, svcs.(map[string]interface{}), proj, pinnedImages)
	if err != nil {
		return err
	}

	fmt.Println("== Hashing services...")
	if err := pinServiceConfigs(svcs.(map[string]interface{}), proj); err != nil {
		return err
	}

	fmt.Println("= Getting app layers metadata...")
	appLayers, err := GetLayers(ctx, images, svcs.(map[string]interface{}), archList)
	if err != nil {
		return err
	}

	if len(appLayers) == 0 {
		return fmt.Errorf("none of the factory architectures %q are supported by App images", archList)
	}

	var layerManifests []distribution.Descriptor
	if createAppLayersManifest {
		fmt.Println("= Posting app layers manifests...")
		layerManifests, err = PostAppLayersManifests(ctx, target, appLayers, dryRun)
		if err != nil {
			return err
		}
	}

	var appLayersMetaBytes []byte
	if len(layersMetaFile) > 0 {
		fmt.Println("= Getting app layers metadata...")
		appLayersMetaBytes, err = GetAppLayersMeta(layersMetaFile, appLayers)
		if err != nil {
			return fmt.Errorf("failed to get app layers metadata: %s", err.Error())
		}
	}

	fmt.Println("= Publishing app...")
	dgst, err := createAndPublishApp(ctx, config, appDir, target, dryRun, layerManifests, appLayersMetaBytes, outputDir)
	if err != nil {
		return err
	}
	if len(digestFile) > 0 {
		if err := os.WriteFile(digestFile, []byte(dgst), 0o640); err != nil {
			return err
		}
	}
	if len(outputDir) > 0 && len(remoteImages) > 0 {
		fmt.Printf("= Not in %s, run `composectl pull` to fetch: %s\n", outputDir, strings.Join(remoteImages, ", "))
	}
	return nil
}

func iterateServices(services map[string]interface{}, proj *types.Project, fn types.ServiceFunc) error {
	return proj.WithServices(nil, func(s types.ServiceConfig) error {
		obj := services[s.Name]
		_, ok := obj.(map[string]interface{})
		if !ok {
			if s.Name == "extensions" {
				fmt.Println("Hacking around https://github.com/compose-spec/compose-go/issues/91")
				return nil
			}
			return fmt.Errorf("service(%s) has invalid format", s.Name)
		}
		return fn(s)
	})
}

func createAndPublishApp(ctx context.Context,
	config map[string]interface{},
	appDir string,
	target string, dryRun bool,
	layerManifests []distribution.Descriptor,
	appLayersMetaData []byte,
	outputDir string) (string, error) {
	pinned, err := yaml.Marshal(config)
	if err != nil {
		return "", err
	}

	pinnedHash := sha256.Sum256(pinned)
	fmt.Printf("  |-> pinned content hash: %x\n", pinnedHash)

	var appContentHashes map[string]string
	buff, appContentHashes, err := createTgz(pinned, appDir)
	if err != nil {
		return "", err
	}

	archHash := sha256.Sum256(buff)
	fmt.Printf("  |-> app archive hash: %x\n", archHash)

	named, err := reference.ParseNormalizedNamed(target)
	if err != nil {
		return "", err
	}
	tag := "latest"
	if tagged, ok := reference.TagNameOnly(named).(reference.Tagged); ok {
		tag = tagged.Tag()
	}

	var repo distribution.Repository
	if len(outputDir) == 0 {
		regc := internal.NewRegistryClient()
		if repo, err = regc.GetRepository(ctx, named); err != nil {
			return "", err
		}
	}

	if dryRun {
		fmt.Println("Pinned compose:")
		fmt.Println(string(pinned))
		fmt.Println("Skipping publishing for dryrun")

		if err := os.WriteFile("/tmp/compose-bundle.tgz", buff, 0755); err != nil {
			return "", err
		}

		return "", nil
	}

	var blobStore internal.BlobStore
	if len(outputDir) == 0 {
		blobStore = repo.Blobs(ctx)
	} else if blobStore, err = internal.NewDirBlobStore(outputDir); err != nil {
		return "", err
	}
	desc, err := blobStore.Put(ctx, v1.AppLayerMediaType, buff)
	if err != nil {
		return "", err
	}
	// enforce App's layer media type to make sure it is the same regardless container registry service
	// (some container registries changes the media type specified by a client)
	desc.MediaType = v1.AppLayerMediaType
	fmt.Println("  |-> app blob: ", desc.Digest.String())

	if os.Getenv("APP_BUNDLE_INDEX_OFF") != "1" && len(appContentHashes) > 0 {
		if d, err := publishAppBundleIndexBlob(ctx, blobStore, appContentHashes); err == nil {
			desc.Annotations = map[string]string{
				v1.AnnotationKeyAppBundleIndexDigest: d.Digest.String(),
				v1.AnnotationKeyAppBundleIndexSize:   strconv.Itoa(int(d.Size)),
			}
			fmt.Println("  |-> app index: ", d.Digest.String())
		} else {
			fmt.Println("  |-> failed to publish app index blob: ", err.Error())
		}
	}

	mb := internal.NewManifestBuilder(blobStore)
	if err := mb.AppendReference(desc); err != nil {
		return "", err
	}

	if appLayersMetaData != nil {
		if d, err := blobStore.Put(ctx, "application/json", appLayersMetaData); err == nil {
			d.Annotations = map[string]string{"layers-meta": "v1"}
			if err := mb.AppendReference(d); err != nil {
				return "", fmt.Errorf("failed to add App layers meta descriptor to the App manifest: %s", err.Error())
			}
			fmt.Println("  |-> app layers meta: ", d.Digest.String())
		} else {
			return "", fmt.Errorf("failed to put App layers meta to the App blob store: %s", err.Error())
		}
	}

	if layerManifests != nil {
		mb.(*internal.ManifestBuilder).SetLayerMetaManifests(layerManifests)
	}

	manifest, err := mb.Build(ctx)
	if err != nil {
		return "", err
	}

	man, ok := manifest.(*ocischema.DeserializedManifest)
	if !ok {
		return "", fmt.Errorf("invalid manifest type, expected *ocischema.DeserializedManifest, got: %T", manifest)
	}
	_, b, err := man.Payload()
	if err != nil {
		return "", err
	}

	fmt.Printf("  |-> manifest size: %d\n", len(b))
	if len(b) >= v1.AppManifestMaxSize {
		return "", fmt.Errorf("app manifest size (%d) exceeds the maximum size limit (%d)", len(b), v1.AppManifestMaxSize)
	}
	var digest digest.Digest
	if len(outputDir) == 0 {
		svc, err := repo.Manifests(ctx, nil)
		if err != nil {
			return "", err
		}
		if digest, err = svc.Put(ctx, man, distribution.WithTag(tag)); err != nil {
			return "", err
		}
	} else {
		d, err := blobStore.Put(ctx, man.MediaType, b)
		if err != nil {
			return "", err
		}
		digest = d.Digest
		// Register the app in the store, so its users find the app without a pull.
		store, err := v1.NewAppStore(outputDir, platforms.DefaultSpec())
		if err != nil {
			return "", err
		}
		if err := store.AddApps([]string{named.Name() + "@" + digest.String()}); err != nil {
			return "", err
		}
	}
	fmt.Println("  |-> manifest: ", digest.String())
	fmt.Println("  |-> uri: ", named.Name()+"@"+digest.String())

	return digest.String(), err
}

func createTgz(composeContent []byte, appDir string) ([]byte, map[string]string, error) {
	if len(composeContent) > v1.AppComposeMaxSize {
		return nil, nil, fmt.Errorf("size of app compose file exceeds the maximum allowed;"+
			" max allowed: %d, size: %d", v1.AppComposeMaxSize, len(composeContent))
	}
	reader, err := archive.TarWithOptions(appDir, &archive.TarOptions{
		Compression:     compression.None,
		ExcludePatterns: getIgnores(appDir),
	})
	if err != nil {
		return nil, nil, err
	}

	composeFound := false
	var buf bytes.Buffer
	appContentHashes := make(map[string]string)
	gzw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gzw)
	tr := tar.NewReader(reader)
	var bundleSize int64
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, err
		}

		// reset the file's timestamps, otherwise hashes of the resultant
		// TGZs will differ even if their content is the same
		hdr.ChangeTime = time.Time{}
		hdr.AccessTime = time.Time{}
		hdr.ModTime = time.Time{}
		bundleSize += hdr.Size
		if bundleSize > v1.AppBundleMaxSize {
			return nil, nil, fmt.Errorf("app bundle size exceeds the maximum allowed: %d", v1.AppBundleMaxSize)
		}
		if hdr.Name == "docker-compose.yml" {
			composeFound = true
			hdr.Size = int64(len(composeContent))
			if err := tw.WriteHeader(hdr); err != nil {
				return nil, nil, fmt.Errorf("unable to add docker-compose.yml header archive: %s", err)
			}
			if _, err := tw.Write(composeContent); err != nil {
				return nil, nil, fmt.Errorf("unable to add docker-compose.yml to archive: %s", err)
			}
			h := sha256.Sum256(composeContent)
			appContentHashes[hdr.Name] = "sha256:" + hex.EncodeToString(h[:])
		} else {
			if err := tw.WriteHeader(hdr); err != nil {
				return nil, nil, fmt.Errorf("unable to add %s header archive: %s", hdr.Name, err)
			}
			var r io.Reader = tr
			var h hash.Hash
			// The index is checked by opening each installed file, so it cannot list a link.
			if hdr.Typeflag == tar.TypeReg {
				if hdr.Size > v1.AppBundleFileMaxSize {
					return nil, nil, fmt.Errorf("size of app bundle file exceeds the maximum allowed;"+
						" file: %s, max allowed: %d, size: %d", hdr.Name, v1.AppBundleFileMaxSize, len(composeContent))
				}
				h = sha256.New()
				r = io.TeeReader(tr, h)
			}
			if _, err := io.Copy(tw, r); err != nil {
				return nil, nil, fmt.Errorf("unable to add %s archive: %s", hdr.Name, err)
			}
			if h != nil {
				appContentHashes[hdr.Name] = "sha256:" + hex.EncodeToString(h.Sum(nil))
			}
		}
	}

	if !composeFound {
		return nil, nil, errors.New("a .composeappignores rule is discarding docker-compose.yml")
	}

	tw.Close()
	gzw.Close()
	return buf.Bytes(), appContentHashes, nil
}

func getIgnores(appDir string) []string {
	file, err := os.Open(filepath.Join(appDir, ".composeappignores"))
	if err != nil {
		return []string{}
	}
	ignores, _ := ignorefile.ReadAll(file)
	file.Close()
	if ignores != nil {
		ignores = append(ignores, ".composeappignores")
	}
	return ignores
}

func pinServiceImages(ctx context.Context,
	images *ImageReader,
	services map[string]interface{},
	proj *types.Project,
	pinnedImages map[string]digest.Digest) (remoteImages []string, err error) {
	err = iterateServices(services, proj, func(s types.ServiceConfig) error {
		name := s.Name
		obj := services[name]
		svc := obj.(map[string]interface{})

		image := s.Image
		if len(image) == 0 {
			return fmt.Errorf("service(%s) missing 'image' attribute", name)
		}
		if s.Build != nil {
			fmt.Printf("Removing service(%s) 'build' stanza\n", name)
			delete(svc, "build")
		}

		fmt.Printf("Pinning %s(%s)\n", name, image)
		named, err := reference.ParseNormalizedNamed(image)
		if err != nil {
			return err
		}

		var digest digest.Digest
		switch v := named.(type) {
		case reference.NamedTagged:
			var ok bool
			if digest, ok, err = images.Tag(ctx, v); err != nil {
				return err
			}
			if !ok {
				repo, err := images.Repo(ctx, named)
				if err != nil {
					return err
				}
				desc, err := repo.Tags(ctx).Get(ctx, v.Tag())
				if err != nil {
					return fmt.Errorf("unable to find image reference(%s): %s", image, err)
				}
				digest = desc.Digest
			}
		case reference.Digested:
			digest = v.Digest()
		default:
			var ok bool
			if digest, ok = pinnedImages[named.Name()]; !ok {
				return fmt.Errorf("invalid reference type for %s: %T. Images must be pinned to a `:<tag>` or `@sha256:<hash>`", named, named)
			}
		}

		man, local, err := images.Manifest(ctx, named, digest)
		if err != nil {
			return fmt.Errorf("unable to find image manifest(%s): %s", image, err)
		}

		// TODO - we should find the intersection of platforms so
		// that we can denote the platforms this app can run on
		pinned := reference.Domain(named) + "/" + reference.Path(named) + "@" + digest.String()

		switch mani := man.(type) {
		case *manifestlist.DeserializedManifestList:
			fmt.Printf("  | ")
			for i, m := range mani.Manifests {
				if i != 0 {
					fmt.Printf(", ")
				}
				fmt.Print(m.Platform.Architecture)
				if m.Platform.Architecture == "arm" {
					fmt.Print(m.Platform.Variant)
				}
			}
		case *schema2.DeserializedManifest, *ocischema.DeserializedManifest:
			break
		default:
			return fmt.Errorf("unexpected manifest: %v", mani)
		}

		fmt.Println("\n  |-> ", pinned)
		if local {
			fmt.Println("  |-> read from the output directory")
		} else {
			remoteImages = append(remoteImages, pinned)
		}
		svc["image"] = pinned
		return nil
	})
	return remoteImages, err
}

func pinServiceConfigs(services map[string]interface{}, proj *types.Project) error {
	return iterateServices(services, proj, func(s types.ServiceConfig) error {
		obj := services[s.Name]
		svc := obj.(map[string]interface{})

		marshalled, err := yaml.Marshal(svc)
		if err != nil {
			return err
		}

		srvh := sha256.Sum256(marshalled)
		fmt.Printf("   |-> %s : %x\n", s.Name, srvh)
		if s.Labels == nil {
			s.Labels = make(map[string]string)
		}
		s.Labels["io.compose-spec.config-hash"] = fmt.Sprintf("%x", srvh)
		svc["labels"] = s.Labels
		return nil
	})
}

func publishAppBundleIndexBlob(
	ctx context.Context,
	blobStore internal.BlobStore,
	appContentHashes map[string]string) (desc distribution.Descriptor, err error) {
	var b []byte
	if b, err = json.Marshal(appContentHashes); err == nil {
		desc, err = blobStore.Put(ctx, "application/json", b)
	}
	return
}
