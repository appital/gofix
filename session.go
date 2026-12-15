// Copyright (c) quickfixengine.org  All rights reserved.
//
// This file may be distributed under the terms of the quickfixengine.org
// license as defined by quickfixengine.org and appearing in the file
// LICENSE included in the packaging of this file.
//
// This file is provided AS IS with NO WARRANTY OF ANY KIND, INCLUDING
// THE WARRANTY OF DESIGN, MERCHANTABILITY AND FITNESS FOR A
// PARTICULAR PURPOSE.
//
// See http://www.quickfixengine.org/LICENSE for licensing information.
//
// Contact ask@quickfixengine.org if any conditions of this licensing
// are not clear to you.

package gofix

import (
	"bytes"
	"errors"
	"fmt"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/appital/gofix/datadictionary"
	"github.com/appital/gofix/internal"
)

// The Session is the primary FIX abstraction for message communication.
type session struct {
	store MessageStore

	log       Log
	metrics   Metrics
	sessionID SessionID

	messageOut chan<- []byte
	messageIn  <-chan fixIn
	// messageInDone is closed on disconnect to stop the read loop sending to
	// messageIn.
	messageInDone chan<- struct{}

	// Application messages are queued up for send here.
	toSend [][]byte

	// Mutex for access to toSend.
	sendMutex sync.Mutex
	// awaitingWriter is set while a send to messageOut may find it full, so
	// that the write loop wakes the session through writerReady once it takes
	// a message.
	awaitingWriter atomic.Bool
	// Mutex to prevent messages being sent when resendRequest is active
	// Must be locked before sendMutex to prevent a potential deadlock
	resendMutex sync.RWMutex

	sessionEvent chan internal.Event
	messageEvent chan bool
	application  Application
	// sessionHandler and interceptor are the Application's optional
	// interfaces, or no-op stand-ins when it does not implement them.
	sessionHandler SessionHandler
	interceptor    MessageInterceptor
	Validator
	stateMachine
	stateTimer *internal.EventTimer
	peerTimer  *internal.EventTimer
	sentReset  bool
	stopOnce   sync.Once

	targetDefaultApplVerID string

	// redactor masks credentials in messages before they are logged, and in
	// admin messages before they are stored.
	redactor *redactor

	admin chan any
	// done is closed when run returns, after which admin has no reader.
	done chan struct{}
	internal.SessionSettings
	transportDataDictionary *datadictionary.DataDictionary
	appDataDictionary       *datadictionary.DataDictionary

	timestampPrecision      TimestampPrecision
	lastCheckedResetSeqTime time.Time

	// incoming is the Message every inbound message is parsed into when
	// ReuseIncomingMessages is enabled.
	incoming *Message
}

// setApplication sets the session's Application, and looks up once which of
// the optional callbacks it implements so that callbacks need no type
// assertion.
func (s *session) setApplication(app Application) {
	s.application = app

	if h, ok := app.(SessionHandler); ok {
		s.sessionHandler = h
	} else {
		var noop noopSessionHandler
		s.sessionHandler = splitSessionHandler{
			OnCreateHandler: implementsOr[OnCreateHandler](app, noop),
			OnLogonHandler:  implementsOr[OnLogonHandler](app, noop),
			OnLogoutHandler: implementsOr[OnLogoutHandler](app, noop),
		}
	}

	if i, ok := app.(MessageInterceptor); ok {
		s.interceptor = i
	} else {
		var noop noopMessageInterceptor
		s.interceptor = splitMessageInterceptor{
			ToAdminInterceptor:   implementsOr[ToAdminInterceptor](app, noop),
			FromAdminInterceptor: implementsOr[FromAdminInterceptor](app, noop),
			ToAppInterceptor:     implementsOr[ToAppInterceptor](app, noop),
		}
	}
}

// incomingMessage returns the Message to parse the next inbound message into.
func (s *session) incomingMessage() *Message {
	if !s.ReuseIncomingMessages {
		return NewMessage()
	}
	if s.incoming == nil {
		s.incoming = NewMessage()
	}
	return s.incoming
}

// retainIncoming returns a version of msg, an inbound message, that remains
// valid after the current message has been processed. With
// ReuseIncomingMessages enabled that is a fresh parse of a copy of its bytes;
// otherwise msg is already safe to keep.
func (s *session) retainIncoming(msg *Message) (*Message, error) {
	if !s.ReuseIncomingMessages {
		return msg, nil
	}

	kept := NewMessage()
	raw := bytes.NewBuffer(bytes.Clone(msg.rawMessage.Bytes()))
	if err := ParseMessageWithDataDictionary(kept, raw, s.transportDataDictionary, s.appDataDictionary); err != nil {
		return nil, err
	}
	kept.ReceiveTime = msg.ReceiveTime
	return kept, nil
}

func (s *session) logError(err error) {
	s.log.OnEvent(err.Error())
}

// TargetDefaultApplicationVersionID returns the default application version ID for messages received by this version.
// Applicable for For FIX.T.1 sessions.
func (s *session) TargetDefaultApplicationVersionID() string {
	return s.targetDefaultApplVerID
}

type connect struct {
	messageOut    chan<- []byte
	messageIn     <-chan fixIn
	messageInDone chan<- struct{}
	err           chan<- error
}

// connect connects the session to a connection's channels. If it succeeds, the
// session closes msgInDone once it disconnects and stops reading msgIn.
func (s *session) connect(msgIn <-chan fixIn, msgInDone chan<- struct{}, msgOut chan<- []byte) error {
	rep := make(chan error)
	select {
	case s.admin <- connect{
		messageOut:    msgOut,
		messageIn:     msgIn,
		messageInDone: msgInDone,
		err:           rep,
	}:
	case <-s.done:
		return errSessionStopped
	}

	return <-rep
}

type stopReq struct{}

func (s *session) stop() {
	// Stop once.
	s.stopOnce.Do(func() {
		select {
		case s.admin <- stopReq{}:
		case <-s.done:
		}
	})
}

type forceStopReq struct{}

// forceStop stops the session without waiting for its Logout to be
// acknowledged, disconnecting it if it is connected. It is used once a stop
// has been waited on for as long as the caller allows.
func (s *session) forceStop() {
	select {
	case s.admin <- forceStopReq{}:
	case <-s.done:
	}
}

type waitChan <-chan any

type waitForInSessionReq struct{ rep chan<- waitChan }

func (s *session) waitForInSessionTime() {
	rep := make(chan waitChan)
	select {
	case s.admin <- waitForInSessionReq{rep}:
	case <-s.done:
		return
	}
	if wait, ok := <-rep; ok {
		<-wait
	}
}

func (s *session) insertSendingTime(msg *Message) {
	sendingTime := time.Now().UTC()

	if s.sessionID.BeginString >= BeginStringFIX42 {
		msg.Header.SetField(tagSendingTime, FIXUTCTimestamp{Time: sendingTime, Precision: s.timestampPrecision})
	} else {
		msg.Header.SetField(tagSendingTime, FIXUTCTimestamp{Time: sendingTime, Precision: Seconds})
	}
}

func optionallySetID(msg *Message, field Tag, value string) {
	if len(value) != 0 {
		msg.Header.SetString(field, value)
	}
}

func (s *session) fillDefaultHeader(msg *Message, inReplyTo *Message) {
	msg.Header.SetString(tagBeginString, s.sessionID.BeginString)
	msg.Header.SetString(tagSenderCompID, s.sessionID.SenderCompID)
	optionallySetID(msg, tagSenderSubID, s.sessionID.SenderSubID)
	optionallySetID(msg, tagSenderLocationID, s.sessionID.SenderLocationID)

	msg.Header.SetString(tagTargetCompID, s.sessionID.TargetCompID)
	optionallySetID(msg, tagTargetSubID, s.sessionID.TargetSubID)
	optionallySetID(msg, tagTargetLocationID, s.sessionID.TargetLocationID)

	s.insertSendingTime(msg)

	if s.EnableLastMsgSeqNumProcessed {
		if inReplyTo != nil {
			if lastSeqNum, err := inReplyTo.Header.GetInt(tagMsgSeqNum); err != nil {
				s.logError(err)
			} else {
				msg.Header.SetInt(tagLastMsgSeqNumProcessed, lastSeqNum)
			}
		} else {
			msg.Header.SetInt(tagLastMsgSeqNumProcessed, s.store.NextTargetMsgSeqNum()-1)
		}
	}
}

func (s *session) shouldSendReset() bool {
	if s.sessionID.BeginString < BeginStringFIX41 {
		return false
	}

	return (s.ResetOnLogon || s.ResetOnDisconnect || s.ResetOnLogout) &&
		s.store.NextTargetMsgSeqNum() == 1 && s.store.NextSenderMsgSeqNum() == 1
}

func (s *session) sendLogon() error {
	return s.sendLogonInReplyTo(s.shouldSendReset(), nil)
}

func (s *session) sendLogonInReplyTo(setResetSeqNum bool, inReplyTo *Message) error {
	logon := NewMessage()
	logon.Header.SetField(tagMsgType, FIXString("A"))
	logon.Header.SetField(tagBeginString, FIXString(s.sessionID.BeginString))
	logon.Header.SetField(tagTargetCompID, FIXString(s.sessionID.TargetCompID))
	logon.Header.SetField(tagSenderCompID, FIXString(s.sessionID.SenderCompID))
	logon.Body.SetField(tagEncryptMethod, FIXString("0"))
	logon.Body.SetField(tagHeartBtInt, FIXInt(s.HeartBtInt.Seconds()))

	if setResetSeqNum {
		logon.Body.SetField(tagResetSeqNumFlag, FIXBoolean(true))
	}

	if len(s.DefaultApplVerID) > 0 {
		logon.Body.SetField(tagDefaultApplVerID, FIXString(s.DefaultApplVerID))
	}

	// Evaluate tag 789.
	if s.EnableNextExpectedMsgSeqNum {
		if inReplyTo != nil {
			targetWantsNextSeqNumToBe, getErr := inReplyTo.Body.GetInt(tagNextExpectedMsgSeqNum)
			if getErr == nil {
				actualNextNum := s.store.NextSenderMsgSeqNum()
				// // Is the 789 we received too high ??
				if targetWantsNextSeqNumToBe > actualNextNum {
					// we can't resend what we never sent! something unrecoverable has happened.
					return RejectLogon{fmt.Sprintf("Tag 789 (NextExpectedMsgSeqNum) is higher than expected. Expected %d, Received %d", actualNextNum, targetWantsNextSeqNumToBe)}
				}
				nextSeqNum := s.store.NextTargetMsgSeqNum()
				logon.Body.SetField(tagNextExpectedMsgSeqNum, FIXInt(nextSeqNum+1))
			}
		} else {
			// We are sending a logon.
			nextseqnum := s.store.NextTargetMsgSeqNum()
			logon.Body.SetField(tagNextExpectedMsgSeqNum, FIXInt(nextseqnum+1))
		}
	}

	if err := s.dropAndSendInReplyTo(logon, inReplyTo); err != nil {
		return err
	}

	return nil
}

func (s *session) buildLogout(reason string) *Message {
	logout := NewMessage()
	logout.Header.SetField(tagMsgType, FIXString("5"))
	logout.Header.SetField(tagBeginString, FIXString(s.sessionID.BeginString))
	logout.Header.SetField(tagTargetCompID, FIXString(s.sessionID.TargetCompID))
	logout.Header.SetField(tagSenderCompID, FIXString(s.sessionID.SenderCompID))
	if reason != "" {
		logout.Body.SetField(tagText, FIXString(reason))
	}

	return logout
}

func (s *session) sendLogout(reason string) error {
	return s.sendLogoutInReplyTo(reason, nil)
}

func (s *session) sendLogoutInReplyTo(reason string, inReplyTo *Message) error {
	logout := s.buildLogout(reason)
	return s.sendInReplyTo(logout, inReplyTo)
}

func (s *session) resend(msg *Message) bool {
	msg.Header.SetField(tagPossDupFlag, FIXBoolean(true))

	var origSendingTime FIXString
	if err := msg.Header.GetField(tagSendingTime, &origSendingTime); err == nil {
		msg.Header.SetField(tagOrigSendingTime, origSendingTime)
	}

	s.insertSendingTime(msg)

	return s.interceptor.ToApp(msg, s.sessionID) == nil
}

// queueForSend will validate, persist, and queue the message for send.
func (s *session) queueForSend(msg *Message) error {
	// resendMutex must always be locked before sendMutex to prevent a potential deadlock.
	// Makes sure that live traffic cannot interleave with replayed messages while processing a ResendRequest.
	s.resendMutex.RLock()
	defer s.resendMutex.RUnlock()

	s.sendMutex.Lock()
	defer s.sendMutex.Unlock()

	msgBytes, err := s.prepMessageForSend(msg, nil)
	if err != nil {
		return err
	}

	s.toSend = append(s.toSend, msgBytes)

	s.notifyMessageOut()

	return nil
}

func (s *session) notifyMessageOut() {
	select {
	case s.messageEvent <- true:
	default:
	}
}

// send will validate, persist, queue the message. If the session is logged on, send all messages in the queue.
func (s *session) send(msg *Message) error {
	return s.sendInReplyTo(msg, nil)
}
func (s *session) sendInReplyTo(msg *Message, inReplyTo *Message) error {
	if !s.IsLoggedOn() {
		return s.queueForSend(msg)
	}

	// resendMutex must always be locked before sendMutex to prevent a potential deadlock
	s.resendMutex.RLock()
	defer s.resendMutex.RUnlock()

	s.sendMutex.Lock()
	defer s.sendMutex.Unlock()

	msgBytes, err := s.prepMessageForSend(msg, inReplyTo)
	if err != nil {
		return err
	}

	s.toSend = append(s.toSend, msgBytes)
	s.sendQueued(true)

	return nil
}

// dropAndReset will drop the send queue and reset the message store.
func (s *session) dropAndReset() error {
	s.sendMutex.Lock()
	defer s.sendMutex.Unlock()

	s.dropQueued()
	return s.store.Reset()
}

// dropAndSend will validate and persist the message, then drops the send queue and sends the message.
func (s *session) dropAndSend(msg *Message) error {
	return s.dropAndSendInReplyTo(msg, nil)
}
func (s *session) dropAndSendInReplyTo(msg *Message, inReplyTo *Message) error {
	s.sendMutex.Lock()
	defer s.sendMutex.Unlock()

	msgBytes, err := s.prepMessageForSend(msg, inReplyTo)
	if err != nil {
		return err
	}

	s.dropQueued()
	s.toSend = append(s.toSend, msgBytes)
	s.sendQueued(true)

	return nil
}

// dropUnpersistedAndSendInReplyTo drops the send queue and sends msg, an admin
// message, with the next sender MsgSeqNum. Unlike dropAndSendInReplyTo, it
// neither persists msg nor advances the sequence number, so that the message
// leaves the session's state as it was.
func (s *session) dropUnpersistedAndSendInReplyTo(msg *Message, inReplyTo *Message) {
	s.sendMutex.Lock()
	defer s.sendMutex.Unlock()

	s.fillDefaultHeader(msg, inReplyTo)
	msg.Header.SetField(tagMsgSeqNum, FIXInt(s.store.NextSenderMsgSeqNum()))
	s.interceptor.ToAdmin(msg, s.sessionID)

	s.dropQueued()
	s.toSend = append(s.toSend, msg.build())
	s.sendQueued(true)
}

func (s *session) prepMessageForSend(msg *Message, inReplyTo *Message) (msgBytes []byte, err error) {
	s.fillDefaultHeader(msg, inReplyTo)
	seqNum := s.store.NextSenderMsgSeqNum()
	msg.Header.SetField(tagMsgSeqNum, FIXInt(seqNum))

	msgType, err := msg.Header.GetBytes(tagMsgType)
	if err != nil {
		return
	}

	isAdmin := isAdminMessageType(msgType)
	if isAdmin {
		s.interceptor.ToAdmin(msg, s.sessionID)
		if bytes.Equal(msgType, msgTypeLogon) {
			var resetSeqNumFlag FIXBoolean
			if msg.Body.Has(tagResetSeqNumFlag) {
				if err = msg.Body.GetField(tagResetSeqNumFlag, &resetSeqNumFlag); err != nil {
					return
				}
			}

			if resetSeqNumFlag.Bool() {
				if err = s.store.Reset(); err != nil {
					return
				}

				s.sentReset = true
				seqNum = s.store.NextSenderMsgSeqNum()
				msg.Header.SetField(tagMsgSeqNum, FIXInt(seqNum))
			}
		}
	} else {
		if err = s.interceptor.ToApp(msg, s.sessionID); err != nil {
			return
		}
	}

	// Message converted to bytes here.
	msgBytes = msg.build()
	if isAdmin {
		// Admin messages are never resent, only gap filled, so the stored
		// copy need not keep credentials.
		err = s.persist(seqNum, s.redactor.redact(msgBytes))
	} else {
		err = s.persist(seqNum, msgBytes)
	}

	return
}

func (s *session) persist(seqNum int, msgBytes []byte) error {
	if !s.DisableMessagePersist {
		return s.store.SaveMessageAndIncrNextSenderMsgSeqNum(seqNum, msgBytes)
	}

	return s.store.IncrNextSenderMsgSeqNum()
}

func (s *session) sendQueued(blockUntilSent bool) {
	for i, msgBytes := range s.toSend {
		if !s.sendBytes(msgBytes, blockUntilSent) {
			s.toSend = s.toSend[i:]
			// A full messageOut wakes the session through writerReady once
			// there is room. Waking it here instead would have it retry in a
			// busy loop for as long as the write loop is busy.
			if s.messageOut == nil {
				s.notifyMessageOut()
			}
			return
		}
	}

	s.dropQueued()
}

func (s *session) dropQueued() {
	s.toSend = s.toSend[:0]
}

func (s *session) EnqueueBytesAndSend(msg []byte) {
	s.sendMutex.Lock()
	defer s.sendMutex.Unlock()

	s.toSend = append(s.toSend, msg)
	s.sendQueued(true)
}

func (s *session) sendBytes(msg []byte, blockUntilSent bool) bool {
	if s.messageOut == nil {
		s.log.OnEventf("Failed to send: disconnected")
		return false
	}

	if blockUntilSent {
		s.messageOut <- msg
		s.log.OnOutgoing(msg)
		s.stateTimer.Reset(s.HeartBtInt)
		return true
	}

	// Set before trying, so that if messageOut is full the write loop is
	// certain to see it when it next takes a message.
	s.awaitingWriter.Store(true)
	select {
	case s.messageOut <- msg:
		s.awaitingWriter.Store(false)
		s.log.OnOutgoing(msg)
		s.stateTimer.Reset(s.HeartBtInt)
		return true
	default:
		return false
	}
}

// writerReady is called by the write loop each time it takes a message from
// messageOut. If a send has found messageOut full since, it wakes the session
// to send the rest of its queue.
func (s *session) writerReady() {
	if s.awaitingWriter.Load() && s.awaitingWriter.Swap(false) {
		s.notifyMessageOut()
	}
}

func (s *session) doTargetTooHigh(reject targetTooHigh) (nextState resendState, err error) {
	s.log.OnEventf("MsgSeqNum too high, expecting %v but received %v", reject.ExpectedTarget, reject.ReceivedTarget)
	return s.sendResendRequest(reject.ExpectedTarget, reject.ReceivedTarget-1)
}

func (s *session) sendResendRequest(beginSeq, endSeq int) (nextState resendState, err error) {
	nextState.resendRangeEnd = endSeq

	resend := NewMessage()
	resend.Header.SetBytes(tagMsgType, msgTypeResendRequest)
	resend.Body.SetField(tagBeginSeqNo, FIXInt(beginSeq))

	var endSeqNo int
	if s.ResendRequestChunkSize != 0 {
		endSeqNo = beginSeq + s.ResendRequestChunkSize - 1
	} else {
		endSeqNo = endSeq
	}

	if endSeqNo < endSeq {
		nextState.currentResendRangeEnd = endSeqNo
	} else {
		if s.sessionID.BeginString < BeginStringFIX42 {
			endSeqNo = 999999
		} else {
			endSeqNo = 0
		}
	}
	resend.Body.SetField(tagEndSeqNo, FIXInt(endSeqNo))

	if err = s.send(resend); err != nil {
		return
	}
	s.log.OnEventf("Sent ResendRequest FROM: %v TO: %v", beginSeq, endSeqNo)

	return
}

func (s *session) handleLogon(msg *Message) error {
	// Check that the Logon is addressed to this session and is fresh before
	// acting on it, so that it cannot refresh or reset the store.
	if err := s.checkHeader(msg); err != nil {
		return err
	}

	// Grab default app ver id from fixt.1.1 logon.
	if s.sessionID.BeginString == BeginStringFIXT11 {
		var targetApplVerID FIXString

		if err := msg.Body.GetField(tagDefaultApplVerID, &targetApplVerID); err != nil {
			return err
		}

		s.targetDefaultApplVerID = string(targetApplVerID)
	}

	resetStore := false
	if s.InitiateLogon {
		s.log.OnEvent("Received logon response")
	} else {
		s.log.OnEvent("Received logon request")
		resetStore = s.ResetOnLogon

		if s.RefreshOnLogon {
			if err := s.store.Refresh(); err != nil {
				return err
			}
		}
	}

	nextSenderMsgNumAtLogonReceived := s.store.NextSenderMsgSeqNum()

	// Make sure this is a valid session before resetting the store.
	if err := s.verifyMsgAgainstAppImpl(msg); err != nil {
		return err
	}

	// With ResetOnLogon, the store is about to be reset, so what the peer
	// expects no longer applies.
	var nextExpected int
	if !resetStore {
		var err error
		if nextExpected, err = s.nextExpectedMsgSeqNum(msg, nextSenderMsgNumAtLogonReceived); err != nil {
			return err
		}
	}

	heartBtInt := s.HeartBtInt
	if !s.InitiateLogon && !s.HeartBtIntOverride {
		var err error
		if heartBtInt, err = s.peerHeartBtInt(msg); err != nil {
			return err
		}
	}

	var resetSeqNumFlag FIXBoolean
	if err := msg.Body.GetField(tagResetSeqNumFlag, &resetSeqNumFlag); err == nil {
		if resetSeqNumFlag {
			if !s.sentReset {
				s.log.OnEvent("Logon contains ResetSeqNumFlag=Y, resetting sequence numbers to 1")
				resetStore = true
			}
		}
	}

	if resetStore {
		if err := s.store.Reset(); err != nil {
			return err
		}
	}

	// The header and the application have already checked the Logon. Too high
	// is checked after logging on, so only too low is left.
	if err := s.checkTargetTooLow(msg); err != nil {
		return err
	}

	if !s.InitiateLogon {
		s.HeartBtInt = heartBtInt

		s.log.OnEvent("Responding to logon request")
		if err := s.sendLogonInReplyTo(resetSeqNumFlag.Bool(), msg); err != nil {
			return err
		}
	}
	s.sentReset = false

	s.peerTimer.Reset(time.Duration(float64(1.2) * float64(s.HeartBtInt)))
	s.sessionHandler.OnLogon(s.sessionID)

	// A NextExpectedMsgSeqNum below ours means the peer missed messages we
	// sent before this Logon, which it is asking for as if by a ResendRequest.
	if nextExpected > 0 && nextExpected < nextSenderMsgNumAtLogonReceived {
		s.log.OnEventf("Logon NextExpectedMsgSeqNum %d is below %d, resending", nextExpected, nextSenderMsgNumAtLogonReceived)
		if err := (inSession{}).resendMessages(s, nextExpected, nextSenderMsgNumAtLogonReceived-1, *msg); err != nil {
			return err
		}
	}

	if err := s.checkTargetTooHigh(msg); err != nil {
		return err
	}

	return s.store.IncrNextTargetMsgSeqNum()
}

// nextExpectedMsgSeqNum returns the NextExpectedMsgSeqNum in a peer's Logon,
// with EnableNextExpectedMsgSeqNum and without ResetSeqNumFlag, or zero.
// nextSender is our next MsgSeqNum when the Logon was received. The peer
// cannot expect a message we have not sent, nor one below 1.
func (s *session) nextExpectedMsgSeqNum(logon *Message, nextSender int) (int, error) {
	if !s.EnableNextExpectedMsgSeqNum || logon.Body.Has(tagResetSeqNumFlag) || !logon.Body.Has(tagNextExpectedMsgSeqNum) {
		return 0, nil
	}

	nextExpected, err := logon.Body.GetInt(tagNextExpectedMsgSeqNum)
	if err != nil {
		return 0, logonRefused{fmt.Sprintf("Invalid NextExpectedMsgSeqNum (%d): %v", tagNextExpectedMsgSeqNum, err)}
	}
	if nextExpected < 1 || nextExpected > nextSender {
		return 0, logonRefused{fmt.Sprintf("NextExpectedMsgSeqNum (%d) must be between 1 and %d, got %d",
			tagNextExpectedMsgSeqNum, nextSender, nextExpected)}
	}
	return nextExpected, nil
}

// peerHeartBtInt returns the heartbeat interval a peer asks for in its Logon.
// Zero, which FIX allows, turns heartbeats off; a negative value or one
// above MaxHeartBtInt refuses the Logon.
func (s *session) peerHeartBtInt(logon *Message) (time.Duration, error) {
	var heartBtInt FIXInt
	if err := logon.Body.GetField(tagHeartBtInt, &heartBtInt); err != nil {
		return 0, logonRefused{fmt.Sprintf("Invalid HeartBtInt (%d): %v", tagHeartBtInt, err)}
	}
	if heartBtInt < 0 || time.Duration(heartBtInt) > s.MaxHeartBtInt/time.Second {
		return 0, logonRefused{fmt.Sprintf("HeartBtInt (%d) must be between 0 and %d, got %d",
			tagHeartBtInt, s.MaxHeartBtInt/time.Second, heartBtInt)}
	}
	return time.Duration(heartBtInt) * time.Second, nil
}

func (s *session) initiateLogout(reason string) (err error) {
	return s.initiateLogoutInReplyTo(reason, nil)
}

func (s *session) initiateLogoutInReplyTo(reason string, inReplyTo *Message) (err error) {
	if err = s.sendLogoutInReplyTo(reason, inReplyTo); err != nil {
		s.logError(err)
		return
	}
	s.log.OnEvent("Inititated logout request")
	time.AfterFunc(s.LogoutTimeout, func() { s.sessionEvent <- internal.LogoutTimeout })
	return
}

func (s *session) verify(msg *Message) MessageRejectError {
	return s.verifySelect(msg, true, true, true)
}

func (s *session) verifyIgnoreSeqNumTooHighOrLow(msg *Message) MessageRejectError {
	return s.verifySelect(msg, false, false, true)
}

func (s *session) verifySelect(msg *Message, checkTooHigh bool, checkTooLow bool, checkAppImpl bool) MessageRejectError {
	if reject := s.checkHeader(msg); reject != nil {
		return reject
	}

	if checkTooLow {
		if reject := s.checkTargetTooLow(msg); reject != nil {
			return reject
		}
	}

	if checkTooHigh {
		if reject := s.checkTargetTooHigh(msg); reject != nil {
			return reject
		}
	}

	if checkAppImpl {
		return s.verifyMsgAgainstAppImpl(msg)
	}

	return nil
}

// checkHeader checks a message's BeginString, CompIDs and, unless the session
// is resending, its SendingTime.
func (s *session) checkHeader(msg *Message) MessageRejectError {
	if reject := s.checkBeginString(msg); reject != nil {
		return reject
	}

	if reject := s.checkCompID(msg); reject != nil {
		return reject
	}

	switch s.stateMachine.State.(type) {
	case resendState:
		//Don't check staleness of a replay
	default:
		if reject := s.checkSendingTime(msg); reject != nil {
			return reject
		}
	}

	return nil
}

func (s *session) verifyMsgAgainstAppImpl(msg *Message) MessageRejectError {
	// Parsing kept a repeated or misplaced tag out of the header, so the
	// checks before this one could not act on it. The message is still
	// rejected, whatever the validator settings.
	if msg.parseReject != nil {
		return msg.parseReject
	}

	if s.Validator != nil {
		if reject := s.Validator.Validate(msg); reject != nil {
			return reject
		}
	}

	return s.fromCallback(msg)
}

func (s *session) fromCallback(msg *Message) MessageRejectError {
	msgType, err := msg.Header.GetBytes(tagMsgType)
	if err != nil {
		return err
	}

	if isAdminMessageType(msgType) {
		return s.interceptor.FromAdmin(msg, s.sessionID)
	}

	return s.application.FromApp(msg, s.sessionID)
}

func (s *session) checkTargetTooLow(msg *Message) MessageRejectError {
	if !msg.Header.Has(tagMsgSeqNum) {
		return RequiredTagMissing(tagMsgSeqNum)
	}

	seqNum, err := msg.Header.GetInt(tagMsgSeqNum)
	if err != nil {
		return err
	}

	if seqNum < s.store.NextTargetMsgSeqNum() {
		return targetTooLow{ReceivedTarget: seqNum, ExpectedTarget: s.store.NextTargetMsgSeqNum()}
	}

	return nil
}

func (s *session) checkTargetTooHigh(msg *Message) MessageRejectError {
	if !msg.Header.Has(tagMsgSeqNum) {
		return RequiredTagMissing(tagMsgSeqNum)
	}

	seqNum, err := msg.Header.GetInt(tagMsgSeqNum)
	if err != nil {
		return err
	}

	if seqNum > s.store.NextTargetMsgSeqNum() {
		return targetTooHigh{ReceivedTarget: seqNum, ExpectedTarget: s.store.NextTargetMsgSeqNum()}
	}

	return nil
}

func (s *session) checkCompID(msg *Message) MessageRejectError {
	senderCompID, haveSender := msg.Header.GetBytes(tagSenderCompID)
	targetCompID, haveTarget := msg.Header.GetBytes(tagTargetCompID)

	switch {
	case haveSender != nil:
		return RequiredTagMissing(tagSenderCompID)
	case haveTarget != nil:
		return RequiredTagMissing(tagTargetCompID)
	case len(targetCompID) == 0:
		return TagSpecifiedWithoutAValue(tagTargetCompID)
	case len(senderCompID) == 0:
		return TagSpecifiedWithoutAValue(tagSenderCompID)
	case s.sessionID.SenderCompID != string(targetCompID) || s.sessionID.TargetCompID != string(senderCompID):
		return compIDProblem()
	}

	return nil
}

func (s *session) checkSendingTime(msg *Message) MessageRejectError {
	if s.SkipCheckLatency {
		return nil
	}

	if ok := msg.Header.Has(tagSendingTime); !ok {
		return RequiredTagMissing(tagSendingTime)
	}

	sendingTime, err := msg.Header.GetTime(tagSendingTime)
	if err != nil {
		return err
	}

	if delta := time.Since(sendingTime); delta <= -1*s.MaxLatency || delta >= s.MaxLatency {
		return sendingTimeAccuracyProblem()
	}

	return nil
}

func (s *session) checkBeginString(msg *Message) MessageRejectError {
	switch beginString, err := msg.Header.GetBytes(tagBeginString); {
	case err != nil:
		return RequiredTagMissing(tagBeginString)
	case s.sessionID.BeginString != string(beginString):
		return incorrectBeginString{}
	}

	return nil
}

func (s *session) drainMessageIn() {
	s.log.OnEventf("Draining %d messages from inbound channel...", len(s.messageIn))
	for {
		select {
		case fixInc, ok := <-s.messageIn:
			if !ok {
				return
			}
			s.Incoming(s, fixInc)
		default:
			return
		}
	}
}

func (s *session) doReject(msg *Message, rej MessageRejectError) error {
	reply := msg.reverseRoute()

	if s.sessionID.BeginString >= BeginStringFIX42 {

		if rej.IsBusinessReject() {
			reply.Header.SetField(tagMsgType, FIXString("j"))
			reply.Body.SetField(tagBusinessRejectReason, FIXInt(rej.RejectReason()))
			if refID := rej.BusinessRejectRefID(); refID != "" {
				reply.Body.SetField(tagBusinessRejectRefID, FIXString(refID))
			}
		} else {
			reply.Header.SetField(tagMsgType, FIXString("3"))
			switch {
			default:
				reply.Body.SetField(tagSessionRejectReason, FIXInt(rej.RejectReason()))
			case rej.RejectReason() > rejectReasonInvalidMsgType && s.sessionID.BeginString == BeginStringFIX42:
				// Fix42 knows up to invalid msg type.
			}

			if refTagID := rej.RefTagID(); refTagID != nil {
				reply.Body.SetField(tagRefTagID, FIXInt(*refTagID))
			}
		}
		reply.Body.SetField(tagText, FIXString(rej.Error()))

		var msgType FIXString
		if err := msg.Header.GetField(tagMsgType, &msgType); err == nil {
			reply.Body.SetField(tagRefMsgType, msgType)
		}
	} else {
		reply.Header.SetField(tagMsgType, FIXString("3"))

		if refTagID := rej.RefTagID(); refTagID != nil {
			reply.Body.SetField(tagText, FIXString(fmt.Sprintf("%s (%d)", rej.Error(), *refTagID)))
		} else {
			reply.Body.SetField(tagText, FIXString(rej.Error()))
		}
	}

	seqNum := new(FIXInt)
	if err := msg.Header.GetField(tagMsgSeqNum, seqNum); err == nil {
		reply.Body.SetField(tagRefSeqNum, seqNum)
	}

	s.log.OnEventf("Message Rejected: %v", rej.Error())
	return s.sendInReplyTo(reply, msg)
}

type fixIn struct {
	bytes       *bytes.Buffer
	receiveTime time.Time

	// pooled is true when bytes came from rawBufferPool, so the session may
	// return it there once the message has been processed.
	pooled bool
}

func (s *session) onDisconnect() {
	s.log.OnEvent("Disconnected")
	if s.ResetOnDisconnect {
		if err := s.dropAndReset(); err != nil {
			s.logError(err)
		}
	}

	s.closeConnection()

	// s.messageIn is buffered so we need to drain it before disconnection
	s.drainMessageIn()

	s.messageIn = nil
}

// closeConnection closes messageOut, which ends the write loop and so closes
// the connection, and messageInDone, which stops the read loop sending to
// messageIn. Messages already in messageIn can still be read.
func (s *session) closeConnection() {
	if s.messageOut != nil {
		close(s.messageOut)
		s.messageOut = nil
	}
	if s.messageInDone != nil {
		close(s.messageInDone)
		s.messageInDone = nil
	}
}

func (s *session) onAdmin(msg any) {
	switch msg := msg.(type) {

	case connect:

		if s.IsConnected() {
			if msg.err != nil {
				msg.err <- errors.New("already connected")
				close(msg.err)
			}
			return
		}

		if !s.IsSessionTime() {
			s.handleDisconnectState(s)
			if msg.err != nil {
				msg.err <- errors.New("connection outside of session time")
				close(msg.err)
			}
			return
		}

		if msg.err != nil {
			close(msg.err)
		}

		s.messageIn = msg.messageIn
		s.messageInDone = msg.messageInDone
		s.messageOut = msg.messageOut
		s.sentReset = false

		s.Connect(s)

	case stopReq:
		s.Stop(s)

	case forceStopReq:
		s.pendingStop = true
		s.setState(s, latentState{})

	case waitForInSessionReq:
		if !s.IsSessionTime() {
			msg.rep <- s.stateMachine.notifyOnInSessionTime
		}
		close(msg.rep)
	}
}

func (s *session) run() {
	s.Start(s)
	var stopChan = make(chan struct{})
	s.stateTimer = internal.NewEventTimer(func() {
		select {
		// Deadlock in write to chan s.sessionEvent after s.Stopped()==true and end of loop session.go:766 because no reader of chan s.sessionEvent.
		case s.sessionEvent <- internal.NeedHeartbeat:
		case <-stopChan:
		}
	})
	s.peerTimer = internal.NewEventTimer(func() {
		select {
		// Deadlock in write to chan s.sessionEvent after s.Stopped()==true and end of loop session.go:766 because no reader of chan s.sessionEvent.
		case s.sessionEvent <- internal.PeerTimeout:
		case <-stopChan:
		}

	})

	// Without this sleep the ticker will be aligned at the millisecond which
	// corresponds to the creation of the session. If the session creation
	// happened at 07:00:00.678 and the session StartTime is 07:30:00, any new
	// connection received between 07:30:00.000 and 07:30:00.677 will be
	// rejected. Aligning the ticker with a round second fixes that.
	time.Sleep(time.Until(time.Now().Truncate(time.Second).Add(time.Second)))

	ticker := time.NewTicker(time.Second)

	defer func() {
		close(stopChan)
		s.stateTimer.Stop()
		s.peerTimer.Stop()
		ticker.Stop()
		close(s.done)
	}()

	for !s.Stopped() {
		s.runOnce(ticker.C)
	}
}

// runOnce handles one event for run. Application callbacks, logs and metrics
// all run here, and nothing above this goroutine recovers, so a panic in any
// of them is recovered here and disconnects only this session.
func (s *session) runOnce(tick <-chan time.Time) {
	defer s.recoverPanic()

	select {

	case msg := <-s.admin:
		s.onAdmin(msg)

	case <-s.messageEvent:
		s.SendAppMessages(s)

	case fixIn, ok := <-s.messageIn:
		if !ok {
			s.Disconnected(s)
		} else {
			s.Incoming(s, fixIn)
		}

	case evt := <-s.sessionEvent:
		s.Timeout(s, evt)

	case now := <-tick:
		s.CheckSessionTime(s, now)
		s.CheckResetTime(s, now)
	}
}

// recoverPanic recovers a panic in runOnce, logs it and disconnects the
// session. It must be deferred directly.
func (s *session) recoverPanic() {
	r := recover()
	if r == nil {
		return
	}

	// The log may panic too, for example if it is what panicked first.
	defer func() {
		if r := recover(); r != nil {
			s.disconnectAfterPanic()
		}
	}()

	s.log.OnEventf("Session panic, disconnecting: %v\n%s", r, debug.Stack())
	s.disconnectAfterPanic()
}

// disconnectAfterPanic leaves the session disconnected, and stopped if a stop
// was requested, whatever state the panic left it in. OnLogout and the log
// may panic again, so if the usual disconnect does not finish the connection
// is closed directly.
func (s *session) disconnectAfterPanic() {
	// A panic while an initiator logs on leaves the session latent with the
	// connection still open.
	holdsConnection := !s.IsConnected() && s.messageOut != nil
	if !s.IsConnected() && !holdsConnection && !s.stateMachine.pendingStop {
		return
	}

	defer func() {
		if recover() == nil {
			return
		}
		s.closeConnection()
		s.messageIn = nil
		s.stateMachine.State = latentState{}
		if s.stateMachine.pendingStop {
			s.stateMachine.stopped = true
		}
	}()

	if holdsConnection {
		s.handleDisconnectState(s)
	}
	s.stateMachine.setState(s, latentState{})
}
