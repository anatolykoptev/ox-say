import DictationCore
import SwiftUI

/// Settings: meetings, permissions, general. One grouped Form; every row says what it does in
/// plain words, and a permission row says whether it works and opens the right System Settings page.
struct SettingsPage: View {
    @ObservedObject var model: MainWindowModel

    private var s: Binding<MeetingSettingsValues> { model.meetingSettings }

    var body: some View {
        Form {
            meetings
            if model.data.meetingSettings.enabled { callApps }
            cueCard
            llmEndpoint
            permissions
            codeVocabulary
            general
        }
        .formStyle(.grouped)
    }

    // MARK: Meetings

    private var meetings: some View {
        Section {
            ToggleRow(title: L10nKey.settingsMeetingsToggle.text, hint: L10nKey.settingsMeetingsToggleFooter.text,
                      isOn: s.enabled)
            if s.wrappedValue.enabled {
                HintedRow(title: L10nKey.settingsWhenCall.text, hint: L10nKey.settingsAutoFooter.text) {
                    Picker("", selection: s.callMode) {
                        ForEach(CallGlobalMode.allCases, id: \.self) { Text($0.titleKey.text).tag($0) }
                    }
                    .labelsHidden().fixedSize()
                }
                HintedRow(title: L10nKey.settingsFolder.text, hint: (s.wrappedValue.folderPath as NSString).abbreviatingWithTildeInPath) {
                    Button(L10nKey.commonChoose.text) { model.actions.chooseNotesFolder() }
                    Button(L10nKey.commonOpen.text) { model.actions.openNotesFolder() }
                }
                if s.wrappedValue.folderSyncsICloud {
                    Label(L10nKey.settingsFolderICloud.text, systemImage: "exclamationmark.triangle.fill")
                        .font(.callout).foregroundStyle(.orange).labelStyle(.titleAndIcon)
                }
                HintedRow(title: L10nKey.settingsKeep.text,
                          hint: s.wrappedValue.retentionVerified ? L10nKey.settingsKeepFooter.text : L10nKey.settingsKeepUnchecked.text) {
                    Picker("", selection: s.retention) {
                        ForEach(MeetingRetention.allCases, id: \.self) { Text($0.titleKey.text).tag($0) }
                    }
                    .labelsHidden().fixedSize()
                }
                // A refused save is said here, on the page that made it (the notice bar of the other pages is not on Settings).
                if let notice = model.data.notice { NoticeBar(text: notice) { model.actions.dismissNotice() } }
                ToggleRow(title: L10nKey.settingsLiveCaptions.text, hint: liveCaptionsHint, isOn: s.liveCaptions)
                    .disabled(!s.wrappedValue.liveCaptionsVerified)
                HintedRow(title: L10nKey.settingsName.text) {
                    NameField(saved: s.wrappedValue.yourName, fallback: s.wrappedValue.yourNameFallback) { s.yourName.wrappedValue = $0 }
                }
                notesWriter
            }
        } header: {
            Text(L10nKey.sectionMeetings.text)
        }
    }

    /// The footer, with what this Mac does by default when the daemon said; the unchecked sentence when it could not be asked.
    private var liveCaptionsHint: String {
        let v = s.wrappedValue
        if !v.liveCaptionsVerified { return L10nKey.settingsKeepUnchecked.text }
        guard let on = v.liveCaptionsDefault else { return L10nKey.settingsLiveCaptionsFooter.text }
        let tail = on ? L10nKey.settingsLiveCaptionsDefaultOn : L10nKey.settingsLiveCaptionsDefaultOff
        return L10nKey.settingsLiveCaptionsFooter.text + " " + tail.text
    }

    private var notesWriter: some View {
        HintedRow(title: L10nKey.settingsNotesWriter.text, hint: L10nKey.settingsNotesWriterFooter.text) {
            switch s.wrappedValue.notesWriter {
            case .ready:
                Label(L10nKey.settingsNotesWriterReady.text, systemImage: "checkmark.circle.fill")
                    .foregroundStyle(.green).labelStyle(.titleAndIcon)
            case .engineFailed(let why):
                VStack(alignment: .trailing, spacing: 4) {
                    Label(L10nKey.settingsNotesWriterReady.text, systemImage: "checkmark.circle.fill")
                        .foregroundStyle(.green).labelStyle(.titleAndIcon)
                    Text(why.text).font(.callout).foregroundStyle(.orange).multilineTextAlignment(.trailing)
                }
            case .missing:
                Text(L10nKey.settingsNotesWriterMissing.text).font(.callout).foregroundStyle(.secondary)
                Button(L10nKey.settingsNotesWriterDownload.text) { model.actions.downloadNotesWriter() }
            case .downloadFailed(let why):
                VStack(alignment: .trailing, spacing: 4) {
                    Text(why.text).font(.callout).foregroundStyle(.orange).multilineTextAlignment(.trailing)
                    Button(L10nKey.settingsNotesWriterDownload.text) { model.actions.downloadNotesWriter() }
                }
            case .downloading(let percent):
                ProgressView(value: Double(percent), total: 100).frame(width: 110)
                Text("\(percent)%").monospacedDigit().foregroundStyle(.secondary)
            case .unavailable(let why):
                Text(why.text).font(.callout).foregroundStyle(.secondary)
            }
        }
    }

    // MARK: Which apps

    private var callApps: some View {
        let global = s.wrappedValue.callMode
        let apps = model.data.meetingSettings.apps
        let effective = { (app: CallApp) in CallPolicy.effectiveMode(for: app.id, global: global, picked: app.mode) }
        let auto = apps.filter { effective($0) == .auto }.count
        let ask = apps.filter { effective($0) == .ask }.count
        // Under Off every app is off; the summary says so instead of two zero counts.
        let summary = global == .off ? L10nKey.settingsCallOff.text : String(format: L10nKey.settingsAppsSummary.text, auto, ask)
        return Section {
            DisclosureGroup(isExpanded: $model.appsExpanded) {
                ForEach(s.apps) { $app in
                    HintedRow(title: app.name, hint: app.noteKey?.text) {
                        Picker("", selection: $app.mode) {
                            Text(String(format: L10nKey.settingsAppsDefault.text,
                                        CallPolicy.effectiveMode(for: app.id, global: global, picked: nil).titleKey.text))
                                .tag(CallAppMode?.none)
                            ForEach(CallAppMode.allCases, id: \.self) { m in Text(m.titleKey.text).tag(CallAppMode?.some(m)) }
                        }
                        .labelsHidden()
                        .fixedSize()
                    }
                }
            } label: {
                HintedRow(title: L10nKey.settingsAppsHeader.text, hint: summary) { EmptyView() }
            }
        }
        .disabled(model.data.meetingSettings.callMode == .off)
    }

    // MARK: Cue card

    /// «Шпаргалка» / "Cue card": the Markdown notes pinned over a call. The TextEditor is the
    /// only editor — the card itself is read-only; the key and the menu row show it.
    private var cueCard: some View {
        Section {
            TextEditor(text: model.cueCardText)
                .font(.body)
                .frame(minHeight: 140, maxHeight: 280)
            // The cap says itself, so a paste or an insert cut at the limit is never silent.
            if model.data.cueCardText.count >= CueCardStore.textLimit {
                Text(L10nKey.cueCardLimit.text).font(.caption).foregroundStyle(.orange)
            }
            HintedRow(title: L10nKey.cueCardHotkey.text) {
                Text(model.data.cueCardKeyTitle ?? "—").foregroundStyle(.secondary)
            }
            HintedRow(title: L10nKey.cueCardMode.text) {
                Picker(L10nKey.cueCardMode.text, selection: model.cueCardMode) {
                    ForEach(CueCardMode.allCases, id: \.self) { Text($0.title.text).tag($0) }
                }
                .pickerStyle(.segmented).labelsHidden().frame(width: 220)
            }
            ToggleRow(title: L10nKey.settingsHints.text, hint: L10nKey.settingsHintsFooter.text, isOn: model.hintsOn)
            HintedRow(title: L10nKey.cueCardBackground.text) {
                Slider(value: model.cueCardBackground, in: CueCardStore.backgroundRange).frame(width: 160)
                Text(model.data.cueCardBackground.formatted(.percent.precision(.fractionLength(0))))
                    .monospacedDigit().foregroundStyle(.secondary).frame(minWidth: 40, alignment: .trailing)
            }
            HStack {
                Button(L10nKey.cueCardInsertConsent.text) { model.actions.insertCueConsent() }
                Spacer()
                Button(L10nKey.cueCardShow.text) { model.actions.showCueCard() }
            }
        } header: {
            Text(L10nKey.cueCardSection.text)
        } footer: {
            Text(L10nKey.cueCardFooter.text)
        }
    }

    // MARK: Model for other apps

    /// The OpenAI-compatible endpoint (#537): other local apps reach the notes model the daemon already runs.
    /// The toggle and the values are the daemon's answer — while it could not be asked the section says nothing
    /// it cannot back.
    private var llmEndpoint: some View {
        let ep = s.wrappedValue.llmEndpoint
        return Section {
            ToggleRow(title: L10nKey.settingsLLMEndpoint.text, hint: L10nKey.settingsLLMEndpointFooter.text,
                      isOn: s.llmEndpoint.on)
            .disabled(!ep.verified)
            if ep.on && ep.verified {
                HintedRow(title: L10nKey.settingsLLMEndpointURL.text, hint: ep.url) {
                    Button(L10nKey.settingsLLMEndpointCopyEndpoint.text) { model.actions.copyText(ep.url) }
                }
                HintedRow(title: L10nKey.settingsLLMEndpointKey.text,
                          hint: ep.keyUnavailable ? L10nKey.settingsLLMEndpointKeyUnavailable.text : ep.key) {
                    Button(L10nKey.settingsLLMEndpointCopyKey.text) { model.actions.copyText(ep.key) }
                        .disabled(ep.key.isEmpty)
                    Button(L10nKey.settingsLLMEndpointRegen.text) { model.actions.regenerateLLMKey() }
                }
                Text(ep.contextLine())
                    .font(.callout).foregroundStyle(.secondary)
            }
        }
    }

    // MARK: Permissions

    private var permissions: some View {
        Section {
            ForEach(model.data.permissions) { item in
                PermissionRow(item: item) { model.actions.openPermissionPane(item.pane) }
            }
        } header: {
            Text(L10nKey.settingsPermissions.text)
        } footer: {
            Text(L10nKey.settingsPermissionsFooter.text)
        }
    }

    // MARK: Code vocabulary

    private var codeVocabulary: some View {
        Section {
            ForEach(CodePack.allCases, id: \.self) { pack in
                Toggle(pack.title, isOn: model.codePack(pack))
            }
        } header: {
            Text(L10nKey.settingsCodeVocab.text)
        } footer: {
            Text(L10nKey.settingsCodeVocabHint.text)
        }
    }

    // MARK: General

    private var general: some View {
        Section {
            Toggle(L10nKey.settingsLogin.text, isOn: model.startAtLogin)
            ToggleRow(title: L10nKey.settingsHideShare.text, hint: L10nKey.settingsHideShareFooter.text,
                      isOn: model.hideOverlaysFromShare)
            HintedRow(title: L10nKey.settingsEngine.text) {
                if model.data.about.engineRunning {
                    Label(L10nKey.settingsEngineRunning.text, systemImage: "checkmark.circle.fill")
                        .foregroundStyle(.green)
                } else {
                    Label(L10nKey.settingsEngineDown.text, systemImage: "exclamationmark.triangle.fill")
                        .foregroundStyle(.orange)
                }
            }
            HintedRow(title: L10nKey.settingsVersion.text(model.data.about.version)) {
                Button(L10nKey.settingsCheckUpdates.text) { model.actions.checkForUpdates() }
            }
        } header: {
            Text(L10nKey.settingsGeneral.text)
        } footer: {
            PrivacyLine(notesFolderSyncs: model.data.meetingSettings.folderSyncsICloud).padding(.top, 4)
        }
    }
}

/// A switch with a line under its title.
private struct ToggleRow: View {
    let title: String
    let hint: String
    @Binding var isOn: Bool

    var body: some View {
        HStack(alignment: .center, spacing: 12) {
            VStack(alignment: .leading, spacing: 2) {
                Text(title)
                Text(hint).font(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
            }
            Spacer(minLength: 12)
            Toggle("", isOn: $isOn).labelsHidden().accessibilityLabel(title).accessibilityHint(hint)
        }
    }
}

/// A permission: a status icon, what it is for, whether it works, and the button that opens its page.
private struct PermissionRow: View {
    let item: PermissionItem
    let fix: () -> Void

    var body: some View {
        HStack(spacing: 12) {
            Image(systemName: item.symbol)
                .frame(width: 22)
                .foregroundStyle(.secondary)
            VStack(alignment: .leading, spacing: 2) {
                Text(item.titleKey.text)
                Text(item.whyKey.text).font(.caption).foregroundStyle(.secondary)
            }
            Spacer(minLength: 12)
            state
            if item.state == .needsAttention {
                Button(L10nKey.permFix.text, action: fix).buttonStyle(.borderedProminent)
            } else {
                Button(L10nKey.permOpenSettings.text, action: fix)
            }
        }
    }

    @ViewBuilder private var state: some View {
        switch item.state {
        case .allowed:
            Label(L10nKey.permAllowed.text, systemImage: "checkmark.circle.fill").foregroundStyle(.green)
        case .needsAttention:
            Label(L10nKey.permAttention.text, systemImage: "exclamationmark.triangle.fill").foregroundStyle(.orange)
        case .unknown:
            Label(L10nKey.permUnknown.text, systemImage: "questionmark.circle").foregroundStyle(.secondary)
        }
    }
}

/// The name in transcripts. It is typed into a draft of its own and saved when the user presses Return or leaves the
/// field, so a space at the end survives ("Anna " before "Karenina"), and a reload never overwrites what is being typed.
private struct NameField: View {
    let saved: String
    let fallback: String
    let commit: (String) -> Void
    @State private var draft = ""
    @FocusState private var focused: Bool

    var body: some View {
        TextField("", text: $draft, prompt: Text(fallback))
            .labelsHidden().multilineTextAlignment(.trailing).frame(width: 220)
            .focused($focused)
            .onAppear { draft = saved }
            // The field stops at the daemon's label cap: what is typed is what a transcript will say.
            .onChange(of: draft) { new in let cut = MeetingLimits.cap(new, to: MeetingLimits.labelMax); if cut != new { draft = cut } }
            .onSubmit { commit(draft) }
            // A name typed and then left by a click on another section is saved, not lost.
            .onDisappear { commit(draft) }
            .onChange(of: focused) { isFocused in if !isFocused { commit(draft) } }
            .onChange(of: saved) { new in if !focused { draft = new } }
    }
}
