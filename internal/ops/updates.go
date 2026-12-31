package ops

import (
	"archive/zip"
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"presto-controls-server/internal/store"
	"presto-shared/wire"
)

// MaxUpdate bounds an uploaded package (a full system update is ~1.5 GB).
const MaxUpdate = 6 << 30

// AddUpdate stores an uploaded system update; its version is in the file. The
// phone checks the signature, so the server needn't be trusted with that.
func (o Ops) AddUpdate(ctx context.Context, who string, r io.Reader) (store.Update, error) {
	var u store.Update
	info, err := o.Srv.StorageInfo()
	if err != nil {
		return u, err
	}
	if info.Free < o.Srv.FloorBytes+MaxUpdate {
		return u, errors.New("not enough free space on the server")
	}
	if err := os.MkdirAll(o.Srv.UpdatesDir, 0o750); err != nil {
		return u, err
	}
	f, err := os.CreateTemp(o.Srv.UpdatesDir, "upload-*")
	if err != nil {
		return u, err
	}
	defer os.Remove(f.Name()) // gone already if it was renamed
	defer f.Close()
	h := sha256.New()
	if u.Size, err = io.Copy(io.MultiWriter(f, h), io.LimitReader(r, MaxUpdate+1)); err != nil {
		return u, err
	}
	if u.Size > MaxUpdate {
		return u, errors.New("the file is too large")
	}
	if err := f.Sync(); err != nil {
		return u, err
	}
	u.Kind = wire.UpdateOS
	if u.Version, err = inspect(f, u.Size); err != nil {
		return u, err
	}
	if u.Version == "" || len(u.Version) > 60 {
		return u, errors.New("this system update has no usable build number")
	}
	u.SHA256 = hex.EncodeToString(h.Sum(nil))
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return u, err
	}
	u.ID = hex.EncodeToString(id[:])
	if err := os.Rename(f.Name(), o.Srv.UpdatePath(u.ID)); err != nil {
		return u, err
	}
	if err := o.Srv.Store.AddUpdate(ctx, u); err != nil {
		_ = os.Remove(o.Srv.UpdatePath(u.ID))
		return u, err
	}
	return u, o.Srv.Store.Audit(ctx, who, "update uploaded", "", u.Kind+" "+u.Version)
}

// inspect returns the build number of a system update (an OTA zip).
func inspect(f io.ReaderAt, size int64) (string, error) {
	z, err := zip.NewReader(f, size)
	if err != nil {
		return "", errors.New("this is not a system update")
	}
	meta, err := z.Open("META-INF/com/android/metadata")
	if err != nil {
		return "", errors.New("this is not a system update")
	}
	defer meta.Close()
	sc := bufio.NewScanner(io.LimitReader(meta, 64<<10))
	sc.Buffer(nil, 64<<10)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "post-build-incremental="); ok {
			return v, nil
		}
	}
	return "", errors.New("this system update has no build number")
}

// Install tells a phone to install a package. The phone downloads it now and
// installs it when nobody is in front of it.
func (o Ops) Install(ctx context.Context, who, device, update string) (string, error) {
	u, err := o.Srv.Store.GetUpdate(ctx, update)
	if err != nil {
		return "", err
	}
	if !o.Srv.Hub.Online(device) {
		return "", errors.New("the phone is offline; try again when it is online")
	}
	args, err := json.Marshal(wire.UpdateInfo{UpdateID: u.ID, Kind: u.Kind, Version: u.Version, Size: u.Size, SHA256: u.SHA256})
	if err != nil {
		return "", err
	}
	ack, err := o.Srv.Hub.Request(ctx, device, wire.TypeCommand, wire.Command{Name: wire.CmdInstallUpdate, Args: args})
	if err != nil {
		return "", fmt.Errorf("the phone did not answer: %w", err)
	}
	if !ack.OK {
		msg := "no reason given"
		if ack.Error != nil {
			msg = ack.Error.Message
		}
		return "", fmt.Errorf("the phone refused: %s", msg)
	}
	return "The phone is downloading it, and installs it when nobody is in front of it.",
		o.Srv.Store.Audit(ctx, who, "install update", device, u.Kind+" "+u.Version)
}

// DeleteUpdate removes a package from the server.
func (o Ops) DeleteUpdate(ctx context.Context, who, id string) error {
	u, err := o.Srv.Store.GetUpdate(ctx, id)
	if err != nil {
		return err
	}
	if err := os.Remove(o.Srv.UpdatePath(u.ID)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := o.Srv.Store.DeleteUpdate(ctx, id); err != nil {
		return err
	}
	return o.Srv.Store.Audit(ctx, who, "update deleted", "", u.Kind+" "+u.Version)
}
