package whatsapp

import (
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// Live photos (WhatsApp "motion photos")
//
// In the waE2E protocol a live photo is a pair of messages:
//   - the still: an ordinary ImageMessage (ContextInfo.pairedMediaType MOTION_PHOTO_PARENT);
//   - the motion part: a separate message whose only content is
//     Message.associatedChildMessage (field 91), a FutureProofMessage wrapping a
//     VideoMessage. Its MessageContextInfo.messageAssociation has associationType
//     MOTION_PHOTO (12) and parentMessageKey = the still's message id; the video's
//     ContextInfo.pairedMediaType is MOTION_PHOTO_CHILD (6).
// whatsmeow does not unwrap associatedChildMessage, so without this the motion part looks
// like an unknown message and is dropped. (The same wrapper carries HD/dual-upload copies,
// association types 5, 10, 19, ...; those are left alone, as before.)

// unwrapAssociated lifts the content of an associatedChildMessage wrapper into e.Message
// when it is the motion part of a live photo. It reports whether it did.
func unwrapAssociated(e *events.Message) bool {
	outer := e.Message
	inner := outer.GetAssociatedChildMessage().GetMessage()
	if inner == nil {
		return false
	}
	if inner.GetDeviceSentMessage().GetMessage() != nil {
		inner = inner.GetDeviceSentMessage().GetMessage()
	}
	if inner.GetEphemeralMessage().GetMessage() != nil {
		inner = inner.GetEphemeralMessage().GetMessage()
	}
	if !isMotionChild(outer, inner) {
		return false
	}
	if inner.MessageContextInfo == nil {
		inner = proto.Clone(inner).(*waE2E.Message)
		inner.MessageContextInfo = outer.GetMessageContextInfo()
	}
	e.Message = inner
	return true
}

func associationOf(outer, inner *waE2E.Message) *waE2E.MessageAssociation {
	if a := outer.GetMessageContextInfo().GetMessageAssociation(); a != nil {
		return a
	}
	return inner.GetMessageContextInfo().GetMessageAssociation()
}

func isMotionChild(outer, inner *waE2E.Message) bool {
	if associationOf(outer, inner).GetAssociationType() == waE2E.MessageAssociation_MOTION_PHOTO {
		return true
	}
	vm := inner.GetVideoMessage()
	return vm != nil && vm.GetContextInfo().GetPairedMediaType() == waE2E.ContextInfo_MOTION_PHOTO_CHILD
}

// motionParentID returns the message id of the still a motion part belongs to ("" if unknown).
func motionParentID(e *events.Message) string {
	for _, m := range []*waE2E.Message{e.RawMessage, e.Message} {
		if id := m.GetMessageContextInfo().GetMessageAssociation().GetParentMessageKey().GetID(); id != "" {
			return id
		}
	}
	return ""
}

// isLiveMotion reports whether the (unwrapped) message is the motion part of a live photo.
func isLiveMotion(e *events.Message, unwrapped bool) bool {
	if unwrapped {
		return true
	}
	vm := e.Message.GetVideoMessage()
	return vm != nil && vm.GetContextInfo().GetPairedMediaType() == waE2E.ContextInfo_MOTION_PHOTO_CHILD
}
