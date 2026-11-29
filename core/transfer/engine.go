package transfer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"dropzone/core/protocol"
	"dropzone/core/security"
)

const (
	SlidingWindowSize = 8
	AckBatchCount     = 4
	AckBatchInterval  = 250 * time.Millisecond
	CheckpointChunks  = 16
)

type ProgressUpdate struct {
	TransferID       string `json:"transfer_id"`
	BytesTransferred int64  `json:"bytes_transferred"`
	TotalBytes       int64  `json:"total_bytes"`
	SpeedBytesPerSec int64  `json:"speed_bytes_per_sec"`
	ETASeconds       int64  `json:"eta_seconds"`
	CurrentFile      string `json:"current_file"`
	FileIndex        int    `json:"file_index"`
	FileCount        int    `json:"file_count"`
}

type Callbacks struct {
	OnStateChanged func(rec PersistedTransfer)
	OnProgress     func(p ProgressUpdate)
}

type ApprovalDecision struct {
	Accepted    bool
	DownloadDir string
	ErrorCode   protocol.ErrorCode
	Message     string
}

type ApprovalFunc func(ctx context.Context, req protocol.TransferRequestBody, sess *security.PeerSession) (ApprovalDecision, error)

// Engine manages active streaming transfers, bounded buffer pools, and pause/cancel control signals.
type Engine struct {
	localDeviceID string
	store         *Store
	callbacks     Callbacks

	mu      sync.Mutex
	active  map[string]*activeHandle
	bufPool sync.Pool
}

type activeHandle struct {
	cancelCause context.CancelCauseFunc
	ctrlCh      chan protocol.TransferControlAction
}

var (
	errPausedByUser    = errors.New("paused by user")
	errCancelledByUser = errors.New("cancelled by user")
)

func NewEngine(localDeviceID string, store *Store, cb Callbacks) *Engine {
	return &Engine{
		localDeviceID: localDeviceID,
		store:         store,
		callbacks:     cb,
		active:        make(map[string]*activeHandle),
		bufPool: sync.Pool{
			New: func() any {
				return make([]byte, protocol.ChunkHeaderSize+protocol.MaxChunkSize)
			},
		},
	}
}

func (e *Engine) Store() *Store {
	return e.store
}

// RequestControl signals an active in-flight transfer to pause or cancel immediately.
func (e *Engine) RequestControl(transferID string, action protocol.TransferControlAction) bool {
	e.mu.Lock()
	h, ok := e.active[transferID]
	e.mu.Unlock()
	if !ok {
		return false
	}
	select {
	case h.ctrlCh <- action:
	default:
	}
	if action == protocol.ControlCancel {
		h.cancelCause(errCancelledByUser)
	} else if action == protocol.ControlPause {
		h.cancelCause(errPausedByUser)
	}
	return true
}

func (e *Engine) registerActive(transferID string, parent context.Context) (context.Context, *activeHandle, func()) {
	ctx, cancel := context.WithCancelCause(parent)
	h := &activeHandle{
		cancelCause: cancel,
		ctrlCh:      make(chan protocol.TransferControlAction, 4),
	}
	e.mu.Lock()
	e.active[transferID] = h
	e.mu.Unlock()
	return ctx, h, func() {
		e.mu.Lock()
		delete(e.active, transferID)
		e.mu.Unlock()
		cancel(nil)
	}
}

func (e *Engine) emitState(rec PersistedTransfer) {
	if e.store != nil {
		_ = e.store.Upsert(rec)
	}
	if e.callbacks.OnStateChanged != nil {
		e.callbacks.OnStateChanged(rec)
	}
}

// Send executes the sender side of a streaming chunked transfer over an authenticated PeerSession.
func (e *Engine) Send(ctx context.Context, sess *security.PeerSession, rec PersistedTransfer) error {
	tidUUID, err := UUIDTo16(rec.TransferID)
	if err != nil {
		return err
	}
	tctx, handle, cleanup := e.registerActive(rec.TransferID, ctx)
	defer cleanup()

	rec.Direction = DirectionSend
	rec.State = StateTransferring
	rec.ErrorCode = ""
	rec.ErrorMessage = ""
	e.emitState(rec)

	// Send TRANSFER_REQUEST
	if err := protocol.WriteControl(sess.Conn, "TRANSFER_REQUEST", newMsgID(), rec.Manifest); err != nil {
		return e.failTransfer(&rec, protocol.ErrDeviceUnavailable, err.Error())
	}

	// Read TRANSFER_RESPONSE while monitoring cancellation
	respEnv, err := readControlWithContext(tctx, sess.Conn)
	if err != nil {
		if errors.Is(context.Cause(tctx), errCancelledByUser) {
			_ = protocol.WriteControl(sess.Conn, "TRANSFER_CONTROL", newMsgID(), protocol.TransferControlBody{TransferID: rec.TransferID, Action: protocol.ControlCancel})
			rec.State = StateCancelled
			e.emitState(rec)
			return nil
		}
		if errors.Is(context.Cause(tctx), errPausedByUser) {
			_ = protocol.WriteControl(sess.Conn, "TRANSFER_CONTROL", newMsgID(), protocol.TransferControlBody{TransferID: rec.TransferID, Action: protocol.ControlPause})
			rec.State = StatePaused
			e.emitState(rec)
			return nil
		}
		return e.failTransfer(&rec, protocol.ErrDeviceUnavailable, err.Error())
	}
	if respEnv.Type == "ERROR" {
		var eb protocol.ErrorBody
		_ = unmarshalJSON(respEnv.Body, &eb)
		return e.failTransfer(&rec, eb.Code, eb.Message)
	}
	if respEnv.Type != "TRANSFER_RESPONSE" {
		return e.failTransfer(&rec, protocol.ErrMalformedFrame, "expected TRANSFER_RESPONSE")
	}

	var resp protocol.TransferResponseBody
	if err := unmarshalJSON(respEnv.Body, &resp); err != nil {
		return e.failTransfer(&rec, protocol.ErrMalformedFrame, "invalid TRANSFER_RESPONSE")
	}
	if !resp.Accepted {
		if resp.ErrorCode == protocol.ErrRejectedByUser || resp.ErrorCode == "" {
			rec.State = StateDeclined
			rec.ErrorCode = protocol.ErrRejectedByUser
			rec.ErrorMessage = "Recipient declined the transfer"
			e.emitState(rec)
			return fmt.Errorf("%s: %s", rec.ErrorCode, rec.ErrorMessage)
		}
		return e.failTransfer(&rec, resp.ErrorCode, resp.Message)
	}

	bitmaps := make(map[uint32]*ChunkBitmap, len(rec.Manifest.Files))
	for _, f := range rec.Manifest.Files {
		bitmaps[f.FileID] = NewChunkBitmap(f.ChunkCount)
	}
	for _, rs := range resp.ResumeState {
		if bm, ok := bitmaps[rs.FileID]; ok {
			bm.ApplyRanges(rs.VerifiedRanges)
		}
	}

	// Calculate initial verified bytes for accurate resume progress
	var ackedBytes int64
	for _, f := range rec.Manifest.Files {
		ackedBytes += verifiedBytesForFile(f, rec.Manifest.ChunkSize, bitmaps[f.FileID])
	}
	rec.BytesTransferred = ackedBytes

	type inboundMsg struct {
		env protocol.Envelope
		err error
	}
	msgCh := make(chan inboundMsg, 32)
	go func() {
		for {
			env, rErr := protocol.ReadControl(sess.Conn)
			select {
			case msgCh <- inboundMsg{env: env, err: rErr}:
			case <-tctx.Done():
				return
			}
			if rErr != nil {
				return
			}
		}
	}()

	inFlight := 0
	var sentBytes int64 = ackedBytes
	startTime := time.Now()
	initialBytes := ackedBytes
	lastProgressEmit := time.Time{}
	completedRemote := false

	processMsg := func(msg inboundMsg) error {
		if msg.err != nil {
			return msg.err
		}
		switch msg.env.Type {
		case "CHUNK_ACK":
			var ack protocol.ChunkAckBody
			if err := unmarshalJSON(msg.env.Body, &ack); err != nil {
				return err
			}
			if bm, ok := bitmaps[ack.FileID]; ok {
				before := bm.VerifiedCount()
				bm.ApplyRanges(ack.AckedRanges)
				delta := int(bm.VerifiedCount() - before)
				if delta > 0 {
					inFlight -= delta
					if inFlight < 0 {
						inFlight = 0
					}
				}
			}
		case "FILE_COMPLETE":
			// Receiver verified and finalized file atomically
		case "TRANSFER_COMPLETE":
			var tc protocol.TransferCompleteBody
			_ = unmarshalJSON(msg.env.Body, &tc)
			if !tc.Success {
				return fmt.Errorf("%s: %s", protocol.ErrHashMismatch, tc.Message)
			}
			completedRemote = true
		case "TRANSFER_CONTROL":
			var ctrl protocol.TransferControlBody
			_ = unmarshalJSON(msg.env.Body, &ctrl)
			if ctrl.Action == protocol.ControlCancel {
				return errCancelledByUser
			}
			if ctrl.Action == protocol.ControlPause {
				return errPausedByUser
			}
		case "ERROR":
			var eb protocol.ErrorBody
			_ = unmarshalJSON(msg.env.Body, &eb)
			return fmt.Errorf("%s: %s", eb.Code, eb.Message)
		}
		return nil
	}

	drainMessages := func(waitForAck bool) error {
		if waitForAck {
			select {
			case <-tctx.Done():
				return context.Cause(tctx)
			case act := <-handle.ctrlCh:
				if act == protocol.ControlCancel {
					return errCancelledByUser
				}
				return errPausedByUser
			case msg := <-msgCh:
				return processMsg(msg)
			}
		}
		for {
			select {
			case act := <-handle.ctrlCh:
				if act == protocol.ControlCancel {
					return errCancelledByUser
				}
				return errPausedByUser
			case msg := <-msgCh:
				if err := processMsg(msg); err != nil {
					return err
				}
			default:
				return nil
			}
		}
	}

	rawBuf := e.bufPool.Get().([]byte)
	defer e.bufPool.Put(rawBuf)
	readSlice := rawBuf[:rec.Manifest.ChunkSize]
	frameBuf := e.bufPool.Get().([]byte)
	defer e.bufPool.Put(frameBuf)

	var sendErr error
fileLoop:
	for fileIdx, fm := range rec.Manifest.Files {
		if fm.Size == 0 {
			continue
		}
		localPath := rec.LocalFilePaths[fm.FileID]
		f, openErr := os.Open(localPath)
		if openErr != nil {
			sendErr = fmt.Errorf("%s: open %s: %w", protocol.ErrFileAccess, fm.RelPath, openErr)
			break fileLoop
		}

		bm := bitmaps[fm.FileID]
		for chunkIdx := uint32(0); chunkIdx < fm.ChunkCount; chunkIdx++ {
			if bm.Has(chunkIdx) {
				continue
			}

			for inFlight >= SlidingWindowSize {
				if err := drainMessages(true); err != nil {
					sendErr = err
					_ = f.Close()
					break fileLoop
				}
			}
			if err := drainMessages(false); err != nil {
				sendErr = err
				_ = f.Close()
				break fileLoop
			}
			if tctx.Err() != nil {
				sendErr = context.Cause(tctx)
				_ = f.Close()
				break fileLoop
			}

			chunkLen := expectedChunkLen(fm, rec.Manifest.ChunkSize, chunkIdx)
			buf := readSlice[:chunkLen]
			offset := int64(chunkIdx) * int64(rec.Manifest.ChunkSize)
			if _, rErr := io.ReadFull(io.NewSectionReader(f, offset, int64(chunkLen)), buf); rErr != nil {
				sendErr = fmt.Errorf("%s: read %s chunk %d: %w", protocol.ErrFileAccess, fm.RelPath, chunkIdx, rErr)
				_ = f.Close()
				break fileLoop
			}

			payload, _ := EncodeChunkPayload(frameBuf, tidUUID, fm.FileID, chunkIdx, buf)
			if wErr := protocol.WriteFrame(sess.Conn, protocol.Frame{
				Type:     protocol.FrameChunkData,
				StreamID: 1,
				Payload:  payload,
			}); wErr != nil {
				sendErr = fmt.Errorf("%s: write chunk: %w", protocol.ErrDeviceUnavailable, wErr)
				_ = f.Close()
				break fileLoop
			}
			inFlight++
			sentBytes += int64(chunkLen)

			now := time.Now()
			if e.callbacks.OnProgress != nil && (lastProgressEmit.IsZero() || now.Sub(lastProgressEmit) >= 100*time.Millisecond) {
				lastProgressEmit = now
				rec.BytesTransferred = sentBytes
				e.callbacks.OnProgress(buildProgress(rec.TransferID, sentBytes, rec.Manifest.TotalBytes, initialBytes, startTime, fm.RelPath, fileIdx, len(rec.Manifest.Files)))
			}
		}
		_ = f.Close()
	}

	if sendErr != nil {
		if errors.Is(sendErr, errCancelledByUser) {
			_ = protocol.WriteControl(sess.Conn, "TRANSFER_CONTROL", newMsgID(), protocol.TransferControlBody{TransferID: rec.TransferID, Action: protocol.ControlCancel})
			rec.State = StateCancelled
			e.emitState(rec)
			return nil
		}
		if errors.Is(sendErr, errPausedByUser) {
			_ = protocol.WriteControl(sess.Conn, "TRANSFER_CONTROL", newMsgID(), protocol.TransferControlBody{TransferID: rec.TransferID, Action: protocol.ControlPause})
			rec.State = StatePaused
			rec.BytesTransferred = sentBytes
			e.emitState(rec)
			return nil
		}
		return e.failTransfer(&rec, protocol.ErrDeviceUnavailable, sendErr.Error())
	}

	// Wait for receiver TRANSFER_COMPLETE confirmation
	for !completedRemote {
		if err := drainMessages(true); err != nil {
			if errors.Is(err, errCancelledByUser) {
				_ = protocol.WriteControl(sess.Conn, "TRANSFER_CONTROL", newMsgID(), protocol.TransferControlBody{TransferID: rec.TransferID, Action: protocol.ControlCancel})
				rec.State = StateCancelled
				e.emitState(rec)
				return nil
			}
			if errors.Is(err, errPausedByUser) {
				_ = protocol.WriteControl(sess.Conn, "TRANSFER_CONTROL", newMsgID(), protocol.TransferControlBody{TransferID: rec.TransferID, Action: protocol.ControlPause})
				rec.State = StatePaused
				e.emitState(rec)
				return nil
			}
			return e.failTransfer(&rec, protocol.ErrDeviceUnavailable, err.Error())
		}
	}

	rec.BytesTransferred = rec.Manifest.TotalBytes
	rec.State = StateCompleted
	e.emitState(rec)
	if e.callbacks.OnProgress != nil {
		e.callbacks.OnProgress(buildProgress(rec.TransferID, rec.Manifest.TotalBytes, rec.Manifest.TotalBytes, initialBytes, startTime, "", len(rec.Manifest.Files), len(rec.Manifest.Files)))
	}
	return nil
}

// Receive handles an incoming TRANSFER_REQUEST over an authenticated PeerSession.
func (e *Engine) Receive(
	ctx context.Context,
	sess *security.PeerSession,
	req protocol.TransferRequestBody,
	defaultDownloadDir string,
	approveFn ApprovalFunc,
) error {
	if err := protocol.ValidateManifest(&req, sess.PeerDeviceID, e.localDeviceID); err != nil {
		_ = protocol.WriteControl(sess.Conn, "TRANSFER_RESPONSE", newMsgID(), protocol.TransferResponseBody{
			TransferID: req.TransferID,
			Accepted:   false,
			ErrorCode:  protocol.ErrInvalidManifest,
			Message:    err.Error(),
		})
		return err
	}

	tidUUID, err := UUIDTo16(req.TransferID)
	if err != nil {
		return err
	}

	tctx, handle, cleanup := e.registerActive(req.TransferID, ctx)
	defer cleanup()

	rec := PersistedTransfer{
		TransferID:      req.TransferID,
		Direction:       DirectionReceive,
		PeerDeviceID:    sess.PeerDeviceID,
		PeerName:        sess.PeerName,
		PeerOS:          sess.PeerOS,
		PeerFingerprint: sess.PeerFingerprint,
		State:           StatePendingApproval,
		Manifest:        req,
		DownloadDir:     defaultDownloadDir,
		TempPaths:       make(map[uint32]string),
		VerifiedRanges:  make(map[uint32][][2]uint32),
		SavedFiles:      make(map[uint32]string),
	}

	// Restore previous verified chunks if resuming an interrupted transfer_id
	if e.store != nil {
		if prev, ok := e.store.Get(req.TransferID); ok && prev.Direction == DirectionReceive && prev.PeerDeviceID == sess.PeerDeviceID && prev.Manifest.TotalBytes == req.TotalBytes && len(prev.Manifest.Files) == len(req.Files) {
			if prev.DownloadDir != "" {
				rec.DownloadDir = prev.DownloadDir
			}
			if prev.TempPaths != nil {
				rec.TempPaths = prev.TempPaths
			}
			if prev.VerifiedRanges != nil {
				rec.VerifiedRanges = prev.VerifiedRanges
			}
			if prev.SavedFiles != nil {
				rec.SavedFiles = prev.SavedFiles
			}
		}
	}

	e.emitState(rec)

	decision, appErr := approveFn(tctx, req, sess)
	if appErr != nil || !decision.Accepted {
		code := protocol.ErrRejectedByUser
		msg := "Transfer declined"
		if decision.ErrorCode != "" {
			code = decision.ErrorCode
		}
		if decision.Message != "" {
			msg = decision.Message
		} else if appErr != nil {
			msg = appErr.Error()
		}
		_ = protocol.WriteControl(sess.Conn, "TRANSFER_RESPONSE", newMsgID(), protocol.TransferResponseBody{
			TransferID: req.TransferID,
			Accepted:   false,
			ErrorCode:  code,
			Message:    msg,
		})
		if errors.Is(context.Cause(tctx), errCancelledByUser) {
			rec.State = StateCancelled
		} else {
			rec.State = StateDeclined
		}
		rec.ErrorCode = code
		rec.ErrorMessage = msg
		e.emitState(rec)
		return fmt.Errorf("%s: %s", code, msg)
	}

	if decision.DownloadDir != "" {
		rec.DownloadDir = decision.DownloadDir
	}
	if err := os.MkdirAll(rec.DownloadDir, 0o755); err != nil {
		_ = protocol.WriteControl(sess.Conn, "TRANSFER_RESPONSE", newMsgID(), protocol.TransferResponseBody{
			TransferID: req.TransferID,
			Accepted:   false,
			ErrorCode:  protocol.ErrFileAccess,
			Message:    err.Error(),
		})
		return e.failTransfer(&rec, protocol.ErrFileAccess, err.Error())
	}

	bitmaps := make(map[uint32]*ChunkBitmap, len(req.Files))
	filesByID := make(map[uint32]protocol.FileMetadata, len(req.Files))
	var alreadyVerifiedBytes int64
	for _, fm := range req.Files {
		filesByID[fm.FileID] = fm
		bm := NewChunkBitmap(fm.ChunkCount)
		if ranges, ok := rec.VerifiedRanges[fm.FileID]; ok {
			// Verify staging file still exists before trusting cached bitmap
			if tp := rec.TempPaths[fm.FileID]; tp != "" {
				if _, statErr := os.Stat(tp); statErr == nil {
					bm.ApplyRanges(ranges)
				}
			} else if _, saved := rec.SavedFiles[fm.FileID]; saved {
				for idx := uint32(0); idx < fm.ChunkCount; idx++ {
					_ = bm.Mark(idx)
				}
			}
		}
		bitmaps[fm.FileID] = bm
		alreadyVerifiedBytes += verifiedBytesForFile(fm, req.ChunkSize, bm)
	}

	remainingBytes := req.TotalBytes - alreadyVerifiedBytes
	if remainingBytes < 0 {
		remainingBytes = 0
	}
	if freeBytes, freeErr := FreeDiskSpaceBytes(rec.DownloadDir); freeErr == nil {
		if freeBytes < uint64(remainingBytes)+DiskSpaceSafetyMarginBytes {
			_ = protocol.WriteControl(sess.Conn, "TRANSFER_RESPONSE", newMsgID(), protocol.TransferResponseBody{
				TransferID: req.TransferID,
				Accepted:   false,
				ErrorCode:  protocol.ErrInsufficientStorage,
				Message:    "Insufficient storage space in destination folder",
			})
			return e.failTransfer(&rec, protocol.ErrInsufficientStorage, "Insufficient storage space")
		}
	}

	stagingDir := filepath.Join(rec.DownloadDir, ".dropzone-staging")
	if err := os.MkdirAll(stagingDir, 0o700); err != nil {
		return e.failTransfer(&rec, protocol.ErrFileAccess, err.Error())
	}

	// Build resume_state and open staging files
	var resumeStates []protocol.FileResumeState
	openTempFiles := make(map[uint32]*os.File)
	closeAllTemps := func() {
		for fid, f := range openTempFiles {
			_ = f.Sync()
			_ = f.Close()
			delete(openTempFiles, fid)
		}
	}
	deleteAllTemps := func() {
		closeAllTemps()
		for _, tp := range rec.TempPaths {
			if tp != "" {
				_ = os.Remove(tp)
			}
		}
		_ = os.Remove(stagingDir)
	}

	for _, fm := range req.Files {
		bm := bitmaps[fm.FileID]
		if bm.VerifiedCount() > 0 {
			resumeStates = append(resumeStates, protocol.FileResumeState{
				FileID:         fm.FileID,
				VerifiedRanges: bm.ToRanges(),
			})
		}
		if _, saved := rec.SavedFiles[fm.FileID]; saved || fm.Size == 0 {
			continue
		}
		tp := rec.TempPaths[fm.FileID]
		if tp == "" {
			tp = filepath.Join(stagingDir, fmt.Sprintf(".dropzone-part-%s-%d", req.TransferID, fm.FileID))
			rec.TempPaths[fm.FileID] = tp
		}
		f, fErr := os.OpenFile(tp, os.O_CREATE|os.O_RDWR, 0o600)
		if fErr != nil {
			closeAllTemps()
			return e.failTransfer(&rec, protocol.ErrFileAccess, fErr.Error())
		}
		openTempFiles[fm.FileID] = f
	}

	rec.State = StateTransferring
	rec.BytesTransferred = alreadyVerifiedBytes
	e.emitState(rec)

	if err := protocol.WriteControl(sess.Conn, "TRANSFER_RESPONSE", newMsgID(), protocol.TransferResponseBody{
		TransferID:  req.TransferID,
		Accepted:    true,
		ResumeState: resumeStates,
	}); err != nil {
		closeAllTemps()
		return e.failTransfer(&rec, protocol.ErrDeviceUnavailable, err.Error())
	}

	// Finalize any 0-byte files immediately
	finalizeBuf := make([]byte, req.ChunkSize)
	finalizeFile := func(fm protocol.FileMetadata) error {
		if _, already := rec.SavedFiles[fm.FileID]; already {
			return nil
		}
		destPath, destErr := ResolveDestinationPath(rec.DownloadDir, fm.RelPath)
		if destErr != nil {
			return destErr
		}
		if fm.Size == 0 {
			emptySum := sha256.Sum256(nil)
			if hex.EncodeToString(emptySum[:]) != fm.SHA256 {
				return fmt.Errorf("%s: empty file hash mismatch", protocol.ErrHashMismatch)
			}
			f, err := os.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
			if err != nil {
				return err
			}
			_ = f.Close()
		} else {
			if f, ok := openTempFiles[fm.FileID]; ok {
				_ = f.Sync()
				_ = f.Close()
				delete(openTempFiles, fm.FileID)
			}
			tp := rec.TempPaths[fm.FileID]
			actualHash, hErr := streamFileSHA256(tp, finalizeBuf)
			if hErr != nil {
				return fmt.Errorf("%s: verify %s: %w", protocol.ErrFileAccess, fm.RelPath, hErr)
			}
			if actualHash != fm.SHA256 {
				return fmt.Errorf("%s: full-file hash mismatch for %s", protocol.ErrHashMismatch, fm.RelPath)
			}
			if rErr := os.Rename(tp, destPath); rErr != nil {
				return fmt.Errorf("%s: finalize %s: %w", protocol.ErrFileAccess, fm.RelPath, rErr)
			}
			_ = os.Chmod(destPath, 0o644)
			delete(rec.TempPaths, fm.FileID)
		}
		rec.SavedFiles[fm.FileID] = destPath
		_ = protocol.WriteControl(sess.Conn, "FILE_COMPLETE", newMsgID(), protocol.FileCompleteBody{
			TransferID: req.TransferID,
			FileID:     fm.FileID,
			SavedName:  filepath.Base(destPath),
		})
		return nil
	}

	for _, fm := range req.Files {
		if fm.Size == 0 {
			if fErr := finalizeFile(fm); fErr != nil {
				closeAllTemps()
				return e.failTransfer(&rec, protocol.ErrHashMismatch, fErr.Error())
			}
		}
	}

	allFilesSaved := func() bool {
		return len(rec.SavedFiles) == len(req.Files)
	}

	pendingAcks := make(map[uint32][][2]uint32)
	pendingAckCount := 0
	lastAckTime := time.Now()
	chunksSinceCheckpoint := 0
	receivedBytes := alreadyVerifiedBytes
	initialBytes := alreadyVerifiedBytes
	startTime := time.Now()
	lastProgressEmit := time.Time{}

	flushAcks := func(force bool) error {
		if pendingAckCount == 0 {
			return nil
		}
		if !force && pendingAckCount < AckBatchCount && time.Since(lastAckTime) < AckBatchInterval {
			return nil
		}
		for fid, ranges := range pendingAcks {
			if err := protocol.WriteControl(sess.Conn, "CHUNK_ACK", newMsgID(), protocol.ChunkAckBody{
				TransferID:  req.TransferID,
				FileID:      fid,
				AckedRanges: ranges,
			}); err != nil {
				return err
			}
		}
		pendingAcks = make(map[uint32][][2]uint32)
		pendingAckCount = 0
		lastAckTime = time.Now()
		return nil
	}

	persistCheckpoints := func() {
		for fid, bm := range bitmaps {
			rec.VerifiedRanges[fid] = bm.ToRanges()
		}
		rec.BytesTransferred = receivedBytes
		if e.store != nil {
			_ = e.store.Upsert(rec)
		}
	}

	type frameMsg struct {
		frame protocol.Frame
		err   error
	}
	frameCh := make(chan frameMsg, 16)
	go func() {
		for {
			fr, rErr := protocol.ReadFrame(sess.Conn)
			select {
			case frameCh <- frameMsg{frame: fr, err: rErr}:
			case <-tctx.Done():
				return
			}
			if rErr != nil {
				return
			}
		}
	}()

	for !allFilesSaved() {
		var msg frameMsg
		select {
		case act := <-handle.ctrlCh:
			if act == protocol.ControlCancel {
				_ = protocol.WriteControl(sess.Conn, "TRANSFER_CONTROL", newMsgID(), protocol.TransferControlBody{TransferID: req.TransferID, Action: protocol.ControlCancel})
				deleteAllTemps()
				rec.State = StateCancelled
				e.emitState(rec)
				return nil
			}
			_ = protocol.WriteControl(sess.Conn, "TRANSFER_CONTROL", newMsgID(), protocol.TransferControlBody{TransferID: req.TransferID, Action: protocol.ControlPause})
			closeAllTemps()
			persistCheckpoints()
			rec.State = StatePaused
			e.emitState(rec)
			return nil
		case <-tctx.Done():
			cause := context.Cause(tctx)
			if errors.Is(cause, errCancelledByUser) {
				_ = protocol.WriteControl(sess.Conn, "TRANSFER_CONTROL", newMsgID(), protocol.TransferControlBody{TransferID: req.TransferID, Action: protocol.ControlCancel})
				deleteAllTemps()
				rec.State = StateCancelled
				e.emitState(rec)
				return nil
			}
			closeAllTemps()
			persistCheckpoints()
			rec.State = StatePaused
			e.emitState(rec)
			return nil
		case msg = <-frameCh:
		}

		if msg.err != nil {
			closeAllTemps()
			persistCheckpoints()
			rec.State = StatePaused
			rec.ErrorCode = protocol.ErrDeviceUnavailable
			rec.ErrorMessage = "Connection interrupted"
			e.emitState(rec)
			return msg.err
		}

		switch msg.frame.Type {
		case protocol.FrameKeepalive:
			continue
		case protocol.FrameControl:
			var env protocol.Envelope
			if err := unmarshalJSON(msg.frame.Payload, &env); err != nil {
				closeAllTemps()
				return e.failTransfer(&rec, protocol.ErrMalformedFrame, err.Error())
			}
			if env.Type == "TRANSFER_CONTROL" {
				var ctrl protocol.TransferControlBody
				_ = unmarshalJSON(env.Body, &ctrl)
				if ctrl.Action == protocol.ControlCancel {
					deleteAllTemps()
					rec.State = StateCancelled
					e.emitState(rec)
					return nil
				}
				if ctrl.Action == protocol.ControlPause {
					closeAllTemps()
					persistCheckpoints()
					rec.State = StatePaused
					e.emitState(rec)
					return nil
				}
			} else if env.Type == "ERROR" {
				var eb protocol.ErrorBody
				_ = unmarshalJSON(env.Body, &eb)
				closeAllTemps()
				persistCheckpoints()
				return e.failTransfer(&rec, eb.Code, eb.Message)
			}
		case protocol.FrameChunkData:
			cf, decErr := DecodeChunkPayload(msg.frame.Payload)
			if decErr != nil {
				closeAllTemps()
				_ = protocol.WriteControl(sess.Conn, "ERROR", newMsgID(), protocol.ErrorBody{Code: protocol.ErrHashMismatch, Message: decErr.Error(), TransferID: req.TransferID})
				return e.failTransfer(&rec, protocol.ErrHashMismatch, decErr.Error())
			}
			if cf.TransferID != tidUUID {
				continue
			}
			fm, ok := filesByID[cf.FileID]
			if !ok || cf.ChunkIndex >= fm.ChunkCount {
				closeAllTemps()
				return e.failTransfer(&rec, protocol.ErrMalformedFrame, "unknown file_id or chunk_index")
			}
			expLen := expectedChunkLen(fm, req.ChunkSize, cf.ChunkIndex)
			if len(cf.Data) != expLen {
				closeAllTemps()
				return e.failTransfer(&rec, protocol.ErrMalformedFrame, "unexpected chunk length")
			}
			bm := bitmaps[cf.FileID]
			if !bm.Has(cf.ChunkIndex) {
				tf := openTempFiles[cf.FileID]
				if tf == nil {
					continue
				}
				offset := int64(cf.ChunkIndex) * int64(req.ChunkSize)
				if _, wErr := tf.WriteAt(cf.Data, offset); wErr != nil {
					closeAllTemps()
					return e.failTransfer(&rec, protocol.ErrFileAccess, wErr.Error())
				}
				_ = bm.Mark(cf.ChunkIndex)
				receivedBytes += int64(len(cf.Data))
			}

			pendingAcks[cf.FileID] = appendRange(pendingAcks[cf.FileID], cf.ChunkIndex)
			pendingAckCount++
			chunksSinceCheckpoint++

			if err := flushAcks(bm.Complete()); err != nil {
				closeAllTemps()
				persistCheckpoints()
				return err
			}
			if chunksSinceCheckpoint >= CheckpointChunks {
				persistCheckpoints()
				chunksSinceCheckpoint = 0
			}

			now := time.Now()
			if e.callbacks.OnProgress != nil && (lastProgressEmit.IsZero() || now.Sub(lastProgressEmit) >= 100*time.Millisecond) {
				lastProgressEmit = now
				e.callbacks.OnProgress(buildProgress(req.TransferID, receivedBytes, req.TotalBytes, initialBytes, startTime, fm.RelPath, len(rec.SavedFiles), len(req.Files)))
			}

			if bm.Complete() {
				if fErr := finalizeFile(fm); fErr != nil {
					closeAllTemps()
					_ = protocol.WriteControl(sess.Conn, "ERROR", newMsgID(), protocol.ErrorBody{Code: protocol.ErrHashMismatch, Message: fErr.Error(), TransferID: req.TransferID})
					return e.failTransfer(&rec, protocol.ErrHashMismatch, fErr.Error())
				}
				persistCheckpoints()
			}
		}
	}

	_ = flushAcks(true)
	_ = os.Remove(stagingDir)
	_ = protocol.WriteControl(sess.Conn, "TRANSFER_COMPLETE", newMsgID(), protocol.TransferCompleteBody{
		TransferID: req.TransferID,
		Success:    true,
	})

	rec.BytesTransferred = req.TotalBytes
	rec.State = StateCompleted
	e.emitState(rec)
	if e.callbacks.OnProgress != nil {
		e.callbacks.OnProgress(buildProgress(req.TransferID, req.TotalBytes, req.TotalBytes, initialBytes, startTime, "", len(req.Files), len(req.Files)))
	}
	return nil
}

func (e *Engine) failTransfer(rec *PersistedTransfer, code protocol.ErrorCode, msg string) error {
	rec.State = StateFailed
	rec.ErrorCode = code
	rec.ErrorMessage = msg
	e.emitState(*rec)
	return fmt.Errorf("%s: %s", code, msg)
}

func readControlWithContext(ctx context.Context, r io.Reader) (protocol.Envelope, error) {
	type res struct {
		env protocol.Envelope
		err error
	}
	ch := make(chan res, 1)
	go func() {
		env, err := protocol.ReadControl(r)
		ch <- res{env: env, err: err}
	}()
	select {
	case <-ctx.Done():
		return protocol.Envelope{}, context.Cause(ctx)
	case out := <-ch:
		return out.env, out.err
	}
}

func expectedChunkLen(fm protocol.FileMetadata, chunkSize int, chunkIdx uint32) int {
	offset := int64(chunkIdx) * int64(chunkSize)
	rem := fm.Size - offset
	if rem >= int64(chunkSize) {
		return chunkSize
	}
	return int(rem)
}

func verifiedBytesForFile(fm protocol.FileMetadata, chunkSize int, bm *ChunkBitmap) int64 {
	if bm == nil || fm.Size == 0 {
		return 0
	}
	var sum int64
	for i := uint32(0); i < fm.ChunkCount; i++ {
		if bm.Has(i) {
			sum += int64(expectedChunkLen(fm, chunkSize, i))
		}
	}
	return sum
}

func appendRange(ranges [][2]uint32, idx uint32) [][2]uint32 {
	if n := len(ranges); n > 0 && ranges[n-1][1]+1 == idx {
		ranges[n-1][1] = idx
		return ranges
	}
	return append(ranges, [2]uint32{idx, idx})
}

func buildProgress(transferID string, bytesDone, totalBytes, initialBytes int64, start time.Time, currentFile string, fileIdx, fileCount int) ProgressUpdate {
	elapsed := time.Since(start).Seconds()
	var speed int64
	var eta int64
	if elapsed > 0.1 {
		sessionDelta := bytesDone - initialBytes
		if sessionDelta > 0 {
			speed = int64(float64(sessionDelta) / elapsed)
		}
	}
	if speed > 0 && totalBytes > bytesDone {
		eta = (totalBytes - bytesDone) / speed
	}
	return ProgressUpdate{
		TransferID:       transferID,
		BytesTransferred: bytesDone,
		TotalBytes:       totalBytes,
		SpeedBytesPerSec: speed,
		ETASeconds:       eta,
		CurrentFile:      currentFile,
		FileIndex:        fileIdx,
		FileCount:        fileCount,
	}
}
