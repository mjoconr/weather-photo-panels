
import plistlib, uuid
def u(): return str(uuid.uuid4()).upper()
TEXT = "3B0F6C1E-5A52-4C8E-9D0B-2E7A61C4F101"
DL = "7C2D9A44-8E31-4B67-A5F2-9C0E13D8B202"
GROUP = "5E8A1D70-2C46-4F93-B1D8-6A4F0E27C303"
END = "9D4B2F16-7A83-4E50-8C29-1B6E5A03D404"

def tok(s, attachments=None):
    v = {"string": s}
    if attachments: v["attachmentsByRange"] = attachments
    return {"Value": v, "WFSerializationType": "WFTextTokenString"}

def text_item(key, value):
    return {"WFItemType": 0, "WFKey": tok(key), "WFValue": value}

repeat_item = {"Value": {"Value": {"Type": "Variable", "VariableName": "Repeat Item"}, "WFSerializationType": "WFTextTokenAttachment"}, "WFSerializationType": "WFTokenAttachmentParameterState"}

actions = [
  {"WFWorkflowActionIdentifier": "is.workflow.actions.comment", "WFWorkflowActionParameters": {
     "WFCommentActionText": "Sends the photos you share to your photo upload link. The link is asked for once, when the shortcut is added."}},
  {"WFWorkflowActionIdentifier": "is.workflow.actions.gettext", "WFWorkflowActionParameters": {
     "UUID": TEXT, "WFTextActionText": "Paste your phone upload link here"}},
  {"WFWorkflowActionIdentifier": "is.workflow.actions.repeat.each", "WFWorkflowActionParameters": {
     "GroupingIdentifier": GROUP, "WFControlFlowMode": 0,
     "WFInput": {"Value": {"Type": "ExtensionInput"}, "WFSerializationType": "WFTextTokenAttachment"}}},
  {"WFWorkflowActionIdentifier": "is.workflow.actions.downloadurl", "WFWorkflowActionParameters": {
     "UUID": DL,
     "WFURL": tok("\ufffc?format=json", {"{0, 1}": {"OutputUUID": TEXT, "OutputName": "Text", "Type": "ActionOutput"}}),
     "WFHTTPMethod": "POST",
     "WFHTTPBodyType": "Form",
     "WFHTTPHeaders": {"Value": {"WFDictionaryFieldValueItems": [text_item("Accept", tok("application/json"))]}, "WFSerializationType": "WFDictionaryFieldValue"},
     "WFFormValues": {"Value": {"WFDictionaryFieldValueItems": [
        {"WFItemType": 5, "WFKey": tok("file"), "WFValue": repeat_item}]}, "WFSerializationType": "WFDictionaryFieldValue"},
     "ShowHeaders": False}},
  {"WFWorkflowActionIdentifier": "is.workflow.actions.repeat.each", "WFWorkflowActionParameters": {
     "UUID": END, "GroupingIdentifier": GROUP, "WFControlFlowMode": 2}},
  {"WFWorkflowActionIdentifier": "is.workflow.actions.notification", "WFWorkflowActionParameters": {
     "WFNotificationActionTitle": "Photo upload",
     "WFNotificationActionBody": tok("\ufffc", {"{0, 1}": {"OutputUUID": DL, "OutputName": "Contents of URL", "Type": "ActionOutput", "Aggrandizements": [{"Type": "WFDictionaryValueVariableAggrandizement", "DictionaryKey": "message"}]}}),
     "WFNotificationActionSound": False}},
]
wf = {
  "WFWorkflowActions": actions,
  "WFWorkflowClientVersion": "2605.0.5",
  "WFWorkflowMinimumClientVersion": 900,
  "WFWorkflowMinimumClientVersionString": "900",
  "WFWorkflowIcon": {"WFWorkflowIconGlyphNumber": 59836, "WFWorkflowIconStartColor": 4292093695},
  "WFWorkflowImportQuestions": [{"ActionIndex": 1, "Category": "Parameter", "DefaultValue": "", "ParameterKey": "WFTextActionText", "Text": "Paste your phone upload link (use Copy link on the upload page)"}],
  "WFWorkflowInputContentItemClasses": ["WFImageContentItem", "WFGenericFileContentItem"],
  "WFWorkflowOutputContentItemClasses": [],
  "WFWorkflowTypes": ["ActionExtension"],
  "WFWorkflowHasOutputFallback": False,
  "WFWorkflowName": "Send Photos",
}
with open("send-photos.unsigned.shortcut", "wb") as f:
    plistlib.dump(wf, f, fmt=plistlib.FMT_BINARY)
print("written")

