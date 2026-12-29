import plistlib, uuid

# Builds the unsigned "Send Photos" shortcut. Sign it on a Mac with
#   shortcuts sign --mode anyone --input send-photos.unsigned.shortcut --output send-photos.shortcut
#
# The shortcut has no import question. It remembers the phone upload link in
# galah-upload-link.txt in the Shortcuts folder in iCloud Drive. When no link is
# saved yet, it takes the link from the clipboard, which the phone upload page
# fills when Add Shortcut is tapped. Run with no photos (from the Shortcuts app),
# it offers to replace the saved link with the one on the clipboard.

LINK_FILE = "galah-upload-link.txt"
LINK_PATTERN = r"https?://[^\s/]+/u/[A-Za-z0-9_-]+"
NO_LINK_MSG = ("No upload link found. Open your photo upload page, tap Add Shortcut "
               "(or Copy link), then run Send Photos again.")

def u(): return str(uuid.uuid4()).upper()

def ref(uuid_=None, name=None, var=None, aggr=None):
    """Attachment dict for an action output, the shortcut input or a named variable."""
    if var is not None:
        v = {"Type": "Variable", "VariableName": var}
    elif uuid_ is None:
        v = {"Type": "ExtensionInput"}
    else:
        v = {"OutputUUID": uuid_, "Type": "ActionOutput", "OutputName": name}
    if aggr: v["Aggrandizements"] = aggr
    return v

def tok(s, attachments=None):
    v = {"string": s}
    if attachments: v["attachmentsByRange"] = attachments
    return {"Value": v, "WFSerializationType": "WFTextTokenString"}

def attach(a):
    """Token string that is just one variable."""
    return tok("\ufffc", {"{0, 1}": a})

def bare(a):
    return {"Value": a, "WFSerializationType": "WFTextTokenAttachment"}

def cond_input(a):
    return {"Type": "Variable", "Variable": bare(a)}

def act(ident, **params):
    return {"WFWorkflowActionIdentifier": ident, "WFWorkflowActionParameters": params}

def text_item(key, value):
    return {"WFItemType": 0, "WFKey": tok(key), "WFValue": value}

class Flow:
    def __init__(self): self.a = []
    def add(self, x): self.a.append(x); return x

    def comment(self, s): self.add(act("is.workflow.actions.comment", WFCommentActionText=s))

    def if_start(self, subject, code, value=None):
        g = u()
        p = {"GroupingIdentifier": g, "WFControlFlowMode": 0, "WFCondition": code, "WFInput": cond_input(subject)}
        if value is not None: p["WFConditionalActionString"] = value
        self.add(act("is.workflow.actions.conditional", **p))
        return g
    def otherwise(self, g): self.add(act("is.workflow.actions.conditional", GroupingIdentifier=g, WFControlFlowMode=1))
    def end_if(self, g): self.add(act("is.workflow.actions.conditional", GroupingIdentifier=g, WFControlFlowMode=2, UUID=u()))

    def get_text(self, a):
        i = u(); self.add(act("is.workflow.actions.detect.text", UUID=i, WFInput=bare(a))); return ref(i, "Text")
    def trim(self, a):
        i = u(); self.add(act("is.workflow.actions.text.trimwhitespace", UUID=i, WFInput=attach(a))); return ref(i, "Updated Text")
    def match_link(self, a):
        i = u(); self.add(act("is.workflow.actions.text.match", UUID=i, text=attach(a),
                              WFMatchTextPattern=LINK_PATTERN, WFMatchTextCaseSensitive=False)); return ref(i, "Matches")
    def first(self, a):
        i = u(); self.add(act("is.workflow.actions.getitemfromlist", UUID=i, WFInput=bare(a), WFItemSpecifier="First Item")); return ref(i, "Item from List")
    def set_var(self, name, a): self.add(act("is.workflow.actions.setvariable", WFVariableName=name, WFInput=bare(a)))
    def stop(self): self.add(act("is.workflow.actions.exit"))
    def alert_stop(self, title, msg):
        self.add(act("is.workflow.actions.alert", WFAlertActionTitle=title, WFAlertActionMessage=msg,
                     WFAlertActionCancelButtonShown=False))
        self.stop()
    def notify(self, title, body):
        self.add(act("is.workflow.actions.notification", WFNotificationActionTitle=title,
                     WFNotificationActionBody=body, WFNotificationActionSound=False))

    def save_link(self, a):
        t = u()
        self.add(act("is.workflow.actions.gettext", UUID=t, WFTextActionText=attach(a)))
        self.add(act("is.workflow.actions.documentpicker.save", WFInput=bare(ref(t, "Text")),
                     WFAskWhereToSave=False, WFFileDestinationPath=LINK_FILE, WFSaveFileOverwrite=True))

    def link_from_clipboard(self):
        """Sets variable Clipboard Link to the upload link on the clipboard, or stops with an alert."""
        c = u(); self.add(act("is.workflow.actions.getclipboard", UUID=c))
        t = self.get_text(ref(c, "Clipboard"))
        m = self.match_link(t)
        g = self.if_start(m, 100)  # has any value
        self.set_var("Clipboard Link", self.first(m))
        self.otherwise(g)
        self.alert_stop("No upload link", NO_LINK_MSG)
        self.end_if(g)

f = Flow()
f.comment("Sends the photos you share to your photo upload link. The link is saved in "
          + LINK_FILE + " in the Shortcuts folder. The first time, it is taken from the clipboard, "
          "which the upload page fills when you tap Add Shortcut. To change the link, copy the new one, "
          "open Send Photos in the Shortcuts app and choose Use link from clipboard.")

# Run from the Shortcuts app with no photos: offer to change the saved link.
top = f.if_start(ref(), 101)  # shortcut input has no value
menu = u()
f.add(act("is.workflow.actions.choosefrommenu", GroupingIdentifier=menu, WFControlFlowMode=0,
          WFMenuPrompt="Send Photos", WFMenuItems=["Use link from clipboard", "Cancel"]))
f.add(act("is.workflow.actions.choosefrommenu", GroupingIdentifier=menu, WFControlFlowMode=1,
          WFMenuItemTitle="Use link from clipboard"))
f.link_from_clipboard()
f.save_link(ref(var="Clipboard Link"))
f.notify("Send Photos", tok("Upload link saved. In Photos, share photos and choose Send Photos."))
f.add(act("is.workflow.actions.choosefrommenu", GroupingIdentifier=menu, WFControlFlowMode=1, WFMenuItemTitle="Cancel"))
f.add(act("is.workflow.actions.choosefrommenu", GroupingIdentifier=menu, WFControlFlowMode=2))
f.stop()
f.otherwise(top)

# Normal run with photos: use the saved link, or take it from the clipboard and save it.
gf = u()
f.add(act("is.workflow.actions.documentpicker.open", UUID=gf, WFGetFilePath=LINK_FILE, WFFileErrorIfNotFound=False))
saved = f.trim(f.get_text(ref(gf, "File")))
m = f.match_link(saved)
g = f.if_start(m, 100)
f.set_var("Upload Link", f.first(m))
f.otherwise(g)
f.link_from_clipboard()
f.save_link(ref(var="Clipboard Link"))
f.set_var("Upload Link", ref(var="Clipboard Link"))
f.end_if(g)

# Coerce the link to a URL, then POST each photo.
ua = u()
f.add(act("is.workflow.actions.url", UUID=ua, WFURLActionURL=attach(ref(var="Upload Link"))))
rep = u()
f.add(act("is.workflow.actions.repeat.each", GroupingIdentifier=rep, WFControlFlowMode=0, WFInput=bare(ref())))
dl = u()
item = {"Value": {"Type": "Variable", "VariableName": "Repeat Item"}, "WFSerializationType": "WFTokenAttachmentParameterState"}
f.add(act("is.workflow.actions.downloadurl", UUID=dl,
          WFURL=tok("\ufffc?format=json", {"{0, 1}": ref(ua, "URL")}),
          WFHTTPMethod="POST", WFHTTPBodyType="Form",
          WFHTTPHeaders={"Value": {"WFDictionaryFieldValueItems": [text_item("Accept", tok("application/json"))]},
                         "WFSerializationType": "WFDictionaryFieldValue"},
          WFFormValues={"Value": {"WFDictionaryFieldValueItems": [
              {"WFItemType": 5, "WFKey": tok("file"), "WFValue": item}]}, "WFSerializationType": "WFDictionaryFieldValue"},
          ShowHeaders=False))
f.add(act("is.workflow.actions.repeat.each", GroupingIdentifier=rep, WFControlFlowMode=2, UUID=u()))
f.notify("Photo upload", attach(ref(dl, "Contents of URL",
         aggr=[{"Type": "WFDictionaryValueVariableAggrandizement", "DictionaryKey": "message"}])))
f.end_if(top)

wf = {
  "WFWorkflowActions": f.a,
  "WFWorkflowClientVersion": "2605.0.5",
  "WFWorkflowMinimumClientVersion": 900,
  "WFWorkflowMinimumClientVersionString": "900",
  "WFWorkflowIcon": {"WFWorkflowIconGlyphNumber": 59836, "WFWorkflowIconStartColor": 4292093695},
  "WFWorkflowImportQuestions": [],
  "WFWorkflowInputContentItemClasses": ["WFImageContentItem", "WFGenericFileContentItem"],
  "WFWorkflowOutputContentItemClasses": [],
  "WFWorkflowTypes": ["ActionExtension"],
  "WFWorkflowHasShortcutInputVariables": True,
  "WFWorkflowHasOutputFallback": False,
  "WFWorkflowName": "Send Photos",
}
with open("send-photos.unsigned.shortcut", "wb") as fh:
    plistlib.dump(wf, fh, fmt=plistlib.FMT_BINARY)
print("written", len(f.a), "actions")
