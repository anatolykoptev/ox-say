import DictationCore
import SwiftUI

/// Settings: meetings, permissions, general. One grouped Form; every row says what it does in
/// plain words, and a permission row says whether it works and opens the right System Settings page.
struct SettingsPage: View {
    @ObservedObject var model: MainWindowModel

    private var s: Binding<MeetingSettingsValues> { model.meetingSettings }

    var body: some View {
        ScrollViewReader { proxy in
            Form {
                meetings
                if model.data.meetingSettings.enabled { callApps }
                hints
                cueCard
                permissions
                codeVocabulary
                llmEndpoint
                commandMode
                general
            }
            .formStyle(.grouped)
            // A deep link (`MainRoute.settingsAnchor`) scrolls to its section once, on arrival or while the page is open.
            .onAppear { scrollToAnchor(proxy) }
            .onChange(of: model.settingsAnchor) { _ in scrollToAnchor(proxy) }
        }
    }

    /// Scrolls to the pending anchor and clears it. Deferred one turn so the form has laid its sections out.
    private func scrollToAnchor(_ proxy: ScrollViewProxy) {
        guard let anchor = model.settingsAnchor else { return }
        DispatchQueue.main.async {
            proxy.scrollTo(anchor, anchor: .top)
            model.settingsAnchor = nil
        }
    }

    // MARK: Meetings

    private var meetings: some View {
        Section {
            Toggle(isOn: s.enabled) {
                Text(L10nKey.settingsMeetingsToggle.text)
                Text(L10nKey.settingsMeetingsToggleFooter.text)
            }
            if s.wrappedValue.enabled {
                Picker(selection: s.callMode) {
                    ForEach(CallGlobalMode.allCases, id: \.self) { Text($0.titleKey.text).tag($0) }
                } label: {
                    Text(L10nKey.settingsWhenCall.text)
                    Text(L10nKey.settingsAutoFooter.text)
                }
                LabeledContent {
                    Button(L10nKey.commonChoose.text) { model.actions.chooseNotesFolder() }
                    Button(L10nKey.commonOpen.text) { model.actions.openNotesFolder() }
                } label: {
                    Text(L10nKey.settingsFolder.text)
                    Text((s.wrappedValue.folderPath as NSString).abbreviatingWithTildeInPath)
                }
                if s.wrappedValue.folderSyncsICloud {
                    Label(L10nKey.settingsFolderICloud.text, systemImage: "exclamationmark.triangle.fill")
                        .font(.callout).foregroundStyle(.orange).labelStyle(.titleAndIcon)
                }
                Picker(selection: s.retention) {
                    ForEach(MeetingRetention.allCases, id: \.self) { Text($0.titleKey.text).tag($0) }
                } label: {
                    Text(L10nKey.settingsKeep.text)
                    Text(s.wrappedValue.retentionVerified ? L10nKey.settingsKeepFooter.text : L10nKey.settingsKeepUnchecked.text)
                }
                // A refused save is said here, on the page that made it (the notice bar of the other pages is not on Settings).
                if let notice = model.data.notice { NoticeBar(text: notice) { model.actions.dismissNotice() } }
                Toggle(isOn: s.liveCaptions) {
                    Text(L10nKey.settingsLiveCaptions.text)
                    Text(liveCaptionsHint)
                }
                .disabled(!s.wrappedValue.liveCaptionsVerified)
                .id(SettingsAnchor.captions)
                LabeledContent(L10nKey.settingsName.text) {
                    NameField(saved: s.wrappedValue.yourName, fallback: s.wrappedValue.yourNameFallback) { s.yourName.wrappedValue = $0 }
                }
                notesWriter
            }
        } header: {
            Text(L10nKey.sectionMeetings.text)
        }
        .id(SettingsAnchor.meetings)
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
        LabeledContent {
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
        } label: {
            Text(L10nKey.settingsNotesWriter.text)
            Text(L10nKey.settingsNotesWriterFooter.text)
        }
    }

    // MARK: Hints during a call

    /// «Подсказки во время звонка»: always shown, so a person scanning the headers finds it with Meetings off too. The
    /// status line is one pure function (`HintsReadiness`) over the values this page already holds.
    private var hints: some View {
        let on = model.data.hintsOn
        let readiness = HintsReadiness.resolve(on: on, model.data.meetingSettings, captionsSaving: model.captionsSaving)
        return Section {
            Toggle(L10nKey.hintsToggle.text, isOn: model.hintsOn)
            // Read-only until the daemon offers a provider choice: no disabled "coming soon" row.
            LabeledContent(L10nKey.hintsModel.text, value: L10nKey.hintsModelLocal.text).disabled(!on)
            LabeledContent(L10nKey.hintsStatus.text) { hintsStatus(readiness) }.disabled(!on)
            Button(L10nKey.cueCardShow.text) { model.actions.showCueCard() }
        } header: {
            Text(L10nKey.hintsTitle.text)
        } footer: {
            Text(L10nKey.hintsFooterLocal.text)
        }
        .id(SettingsAnchor.hints)
    }

    private func hintsStatus(_ readiness: HintsReadiness) -> some View {
        VStack(alignment: .trailing, spacing: 6) {
            if case .modelDownloading(let percent) = readiness {
                HStack {
                    ProgressView(value: Double(percent), total: 100).frame(width: 110)
                    Text("\(percent)%").monospacedDigit().foregroundStyle(.secondary)
                }
            } else if let message = readiness.messageText {
                Label(message, systemImage: readiness.symbol ?? "circle")
                    .labelStyle(.titleAndIcon).foregroundStyle(readiness.tone.color).multilineTextAlignment(.trailing)
            }
            if let action = readiness.action {
                Button(action.title.text) { perform(action) }
            }
        }
    }

    private func perform(_ action: HintsReadiness.Action) {
        switch action {
        case .goToMeetings: model.settingsAnchor = HintsReadiness.anchor(of: action)
        case .turnOnCaptions: model.setMeetingSettings(HintsReadiness.turningOnCaptions(model.data.meetingSettings))
        case .downloadModel: model.actions.downloadNotesWriter()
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
                    Picker(selection: $app.mode) {
                        Text(String(format: L10nKey.settingsAppsDefault.text,
                                    CallPolicy.effectiveMode(for: app.id, global: global, picked: nil).titleKey.text))
                            .tag(CallAppMode?.none)
                        ForEach(CallAppMode.allCases, id: \.self) { m in Text(m.titleKey.text).tag(CallAppMode?.some(m)) }
                    } label: {
                        Text(app.name)
                        if let note = app.noteKey { Text(note.text) }
                    }
                }
            } label: {
                LabeledContent(L10nKey.settingsAppsHeader.text, value: summary)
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
                .accessibilityLabel(L10nKey.cueCardSection.text)
            // The cap says itself, so a paste or an insert cut at the limit is never silent.
            if model.data.cueCardText.count >= CueCardStore.textLimit {
                Text(L10nKey.cueCardLimit.text).font(.caption).foregroundStyle(.orange)
            }
            LabeledContent(L10nKey.cueCardHotkey.text, value: model.data.cueCardKeyTitle ?? "—")
            LabeledContent(L10nKey.cueCardBackground.text) {
                Slider(value: model.cueCardBackground, in: CueCardStore.backgroundRange) { Text(L10nKey.cueCardBackground.text) }
                    .labelsHidden().frame(width: 160)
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
        .id(SettingsAnchor.cueCard)
    }

    // MARK: Model for other apps

    /// The OpenAI-compatible endpoint (#537): other local apps reach the notes model the daemon already runs.
    /// The toggle and the values are the daemon's answer — while it could not be asked the section says nothing
    /// it cannot back.
    private var llmEndpoint: some View {
        let ep = s.wrappedValue.llmEndpoint
        return Section {
            Toggle(isOn: s.llmEndpoint.on) {
                Text(L10nKey.settingsLLMEndpoint.text)
                Text(L10nKey.settingsLLMEndpointFooter.text)
            }
            .disabled(!ep.verified)
            if ep.on && ep.verified {
                LabeledContent {
                    Button(L10nKey.settingsLLMEndpointCopyEndpoint.text) { model.actions.copyText(ep.url) }
                } label: {
                    Text(L10nKey.settingsLLMEndpointURL.text)
                    Text(ep.url)
                }
                LabeledContent {
                    Button(L10nKey.settingsLLMEndpointCopyKey.text) { model.actions.copyText(ep.key) }
                        .disabled(ep.key.isEmpty)
                    Button(L10nKey.settingsLLMEndpointRegen.text) { model.actions.regenerateLLMKey() }
                } label: {
                    Text(L10nKey.settingsLLMEndpointKey.text)
                    Text(ep.keyUnavailable ? L10nKey.settingsLLMEndpointKeyUnavailable.text : ep.key)
                }
                Text(ep.contextLine())
                    .font(.callout).foregroundStyle(.secondary)
            }
        } header: {
            Text(L10nKey.settingsLLMEndpointSection.text)
        }
    }

    // MARK: Command mode

    private var commandMode: some View {
        let command = model.data.command
        return Section {
            Toggle(isOn: Binding(get: { model.data.command.enabled },
                                 set: { model.data.command.enabled = $0; model.actions.setCommandMode($0) })) {
                Text(L10nKey.settingsCommandToggle.text)
                Text(L10nKey.settingsCommandToggleFooter.text)
            }
            .disabled(!command.verified)
            Toggle(isOn: Binding(get: { model.data.command.speakAnswers },
                                 set: { model.data.command.speakAnswers = $0; model.actions.setCommandSpeak($0) })) {
                Text(L10nKey.settingsCommandSpeak.text)
                Text(L10nKey.settingsCommandSpeakFooter.text)
            }
            LabeledContent {
                Text(CommandShortcut.title).foregroundStyle(.secondary)
            } label: {
                Text(L10nKey.settingsCommandHotkey.text)
            }
            TextField(L10nKey.settingsCommandStartHook.text, text: Binding(
                get: { model.data.command.startHook },
                set: { model.data.command.startHook = $0; model.actions.setCommandHook(.start, $0) }))
            TextField(L10nKey.settingsCommandEndHook.text, text: Binding(
                get: { model.data.command.endHook },
                set: { model.data.command.endHook = $0; model.actions.setCommandHook(.end, $0) }))
            Text(L10nKey.settingsCommandHooksFooter.text)
                .font(.callout).foregroundStyle(.secondary)
        } header: {
            Text(L10nKey.settingsCommandSection.text)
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
        .id(SettingsAnchor.permissions)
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
            Toggle(isOn: model.hideOverlaysFromShare) {
                Text(L10nKey.settingsHideShare.text)
                Text(L10nKey.settingsHideShareFooter.text)
            }
            LabeledContent(L10nKey.settingsEngine.text) {
                if model.data.about.engineRunning {
                    Label(L10nKey.settingsEngineRunning.text, systemImage: "checkmark.circle.fill")
                        .foregroundStyle(.green)
                } else {
                    Label(L10nKey.settingsEngineDown.text, systemImage: "exclamationmark.triangle.fill")
                        .foregroundStyle(.orange)
                }
            }
            LabeledContent(L10nKey.settingsVersion.text(model.data.about.version)) {
                Button(L10nKey.settingsCheckUpdates.text) { model.actions.checkForUpdates() }
            }
        } header: {
            Text(L10nKey.settingsGeneral.text)
        } footer: {
            PrivacyLine(notesFolderSyncs: model.data.meetingSettings.folderSyncsICloud).padding(.top, 4)
        }
    }
}

private extension HintsReadiness.Tone {
    var color: Color {
        switch self {
        case .secondary: return .secondary
        case .orange: return .orange
        case .green: return .green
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
        TextField(L10nKey.settingsName.text, text: $draft, prompt: Text(fallback))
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
