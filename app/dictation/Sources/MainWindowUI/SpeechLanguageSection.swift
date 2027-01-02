import AppKit
import DictationCore
import SwiftUI

/// Settings: the language the person dictates in, its download, and the downloads nothing uses.
struct SpeechLanguageSection: View {
    @ObservedObject var model: MainWindowModel

    private var values: SpeechLanguageValues { model.data.speechLanguage }
    private var locale: Locale { L10nBundle.locale }

    var body: some View {
        if values.availability != .hidden {
            Section {
                if let status = values.status {
                    current(status)
                    if SpeechLanguageText.russianOnParakeet(status) {
                        russianOffer(status)
                    } else {
                        download(status)
                    }
                }
                if let problem = values.problem {
                    warning(problem)
                }
                ForEach(values.downloaded) { item in
                    if let status = values.status { downloadedRow(item, status) }
                }
            } header: {
                Text(L10nKey.speechTitle.text)
            } footer: {
                VStack(alignment: .leading, spacing: 4) {
                    if values.availability == .unreachable { Text(L10nKey.speechUnreachable.text) }
                    if values.status?.locked == true { Text(L10nKey.speechLocked.text) }
                    if !values.downloaded.isEmpty { Text(L10nKey.speechDownloadedFooter.text) }
                }
            }
        }
    }

    private func current(_ status: SpeechLanguageStatus) -> some View {
        LabeledContent {
            Text(SpeechLanguageText.name(status.language, in: status, locale: locale))
            Button(L10nKey.speechChange.text) {
                model.speechPicker.open(current: status.language)
                model.speechPickerOpen = true
            }
                .disabled(!values.canChange || status.locked)
                .accessibilityLabel(L10nKey.speechChangeLabel.text)
        } label: {
            Text(L10nKey.speechLanguage.text)
            if values.availability == .ready { Text(SpeechLanguageText.summary(status, locale: locale)) }
        }
        .sheet(isPresented: $model.speechPickerOpen) {
            SpeechLanguagePicker(status: status, state: $model.speechPicker) { picked in
                model.speechPickerOpen = false
                if let picked { model.actions.chooseSpeechLanguage(picked) }
            }
        }
    }

    private func russianOffer(_ status: SpeechLanguageStatus) -> some View {
        var bytes: Int64?
        if case .missing(let total) = SpeechDownloadPhase.of(status.pack) { bytes = total }
        return LabeledContent {
            Button(bytes.map { L10nKey.speechDownload.text(SpeechLanguageText.size($0, locale: locale)) }
                   ?? L10nKey.speechRussianSwitch.text) {
                model.actions.chooseSpeechLanguage(status.language)
            }
            .disabled(!values.canChange || status.locked)
        } label: {
            Text(L10nKey.speechRussianOfferTitle.text)
            Text(L10nKey.speechRussianOfferDetail.text)
        }
    }

    @ViewBuilder private func download(_ status: SpeechLanguageStatus) -> some View {
        switch SpeechDownloadPhase.of(status.pack) {
        // The sentence under the language's name says it is being checked.
        case .ready, .checking:
            EmptyView()
        case .missing(let bytes):
            LabeledContent {
                Button(L10nKey.speechDownload.text(SpeechLanguageText.size(bytes, locale: locale))) {
                    model.actions.chooseSpeechLanguage(status.language)
                }
                .disabled(!values.canChange)
            } label: {
                Text(L10nKey.speechNotDownloaded.text)
            }
        case .downloading(let done, let total):
            VStack(alignment: .leading, spacing: 6) {
                ProgressView(value: Double(min(done, total)), total: Double(max(total, 1))) {
                    Text(L10nKey.speechProgress.text(SpeechLanguageText.size(done, locale: locale),
                                                     SpeechLanguageText.size(total, locale: locale)))
                        .monospacedDigit()
                }
                .accessibilityLabel(L10nKey.speechProgressLabel.text)
                HStack(alignment: .firstTextBaseline) {
                    if values.availability == .ready {
                        Text(L10nKey.speechKeepsWorking.text).font(.callout).foregroundStyle(.secondary)
                    }
                    Spacer(minLength: 12)
                    Button(L10nKey.speechCancelDownload.text) { model.actions.cancelSpeechDownload() }
                        .disabled(!values.canChange)
                }
            }
        case .failed(let why):
            LabeledContent {
                // Cancelling goes back to the language that was in use.
                Button(L10nKey.commonCancel.text) { model.actions.cancelSpeechDownload() }
                    .disabled(!values.canChange)
                Button(L10nKey.commonRetry.text) { model.actions.chooseSpeechLanguage(status.language) }
                    .disabled(!values.canChange)
            } label: {
                warning(why.text)
            }
        }
    }

    private func warning(_ text: String) -> some View {
        // Only the icon is tinted: orange text is too faint to read.
        Label { Text(text) } icon: { Image(systemName: "exclamationmark.triangle.fill").foregroundStyle(.orange) }
            .font(.callout).labelStyle(.titleAndIcon)
    }

    private func downloadedRow(_ item: SpeechDownloadedLanguage, _ status: SpeechLanguageStatus) -> some View {
        let names = SpeechLanguageText.downloadedName(item, in: status, locale: locale)
        return LabeledContent {
            Button(L10nKey.speechRemove.text) { model.actions.removeSpeechDownload(item.id) }
                .disabled(!values.canChange)
                .accessibilityLabel(L10nKey.speechRemoveLabel.text(names))
        } label: {
            Text(names)
            Text(SpeechLanguageText.size(item.bytes, locale: locale))
        }
    }
}

/// The languages with a search field. A field of its own: `.searchable` draws into a window toolbar, which a macOS
/// sheet does not have. Nothing is chosen, and so nothing downloads, without a button, Return or a double-click.
struct SpeechLanguagePicker: View {
    let status: SpeechLanguageStatus
    @Binding var state: SpeechPickerState
    /// The chosen code, nil when the sheet was dismissed.
    let finish: (String?) -> Void
    @FocusState private var searching: Bool

    private var locale: Locale { L10nBundle.locale }

    var body: some View {
        // For drawing only: an action asks `state` again, see SpeechPickerState.lines.
        let choices = state.lines(in: status, locale: locale)
        let picked = state.picked(in: status, locale: locale)
        VStack(alignment: .leading, spacing: 12) {
            Text(L10nKey.speechPickerTitle.text).font(.headline)
            TextField(L10nKey.speechPickerSearch.text,
                      text: Binding(get: { state.query }, set: { state.search($0, in: status, locale: locale) }))
                .textFieldStyle(.roundedBorder)
                .accessibilityLabel(L10nKey.speechPickerSearch.text)
                .focused($searching)
                .onKeyPress(.upArrow) { state.move(-1, in: status, locale: locale); return .handled }
                .onKeyPress(.downArrow) { state.move(1, in: status, locale: locale); return .handled }
            List(choices, selection: $state.selection) { row($0) }
                .listStyle(.bordered(alternatesRowBackgrounds: true))
                .contextMenu(forSelectionType: String.self) { _ in } primaryAction: { ids in
                    let lines = state.lines(in: status, locale: locale)
                    if let choice = SpeechLanguageText.picked(ids.first, in: lines) { finish(choice.code) }
                }
                .overlay {
                    if choices.isEmpty { Text(L10nKey.speechPickerNone.text).foregroundStyle(.secondary) }
                }
                .background(KeepsRowInView(code: state.selection,
                                           row: choices.firstIndex { $0.code == state.selection }))
            if let picked {
                VStack(alignment: .leading, spacing: 4) {
                    if picked.downloadBytes > 0 {
                        Text(L10nKey.speechPickerSelected.text(picked.localName,
                                                              SpeechLanguageText.size(picked.downloadBytes, locale: locale)))
                    }
                    if SpeechLanguageText.stopsDownload(picked.code, in: status) { Text(L10nKey.speechDownloadStops.text) }
                }
                .font(.callout)
            }
            HStack {
                Spacer()
                Button(L10nKey.commonCancel.text) { finish(nil) }.keyboardShortcut(.cancelAction)
                Button((picked?.downloadBytes ?? 0) > 0 ? L10nKey.speechPickerDownload.text : L10nKey.speechPickerChoose.text) {
                    if let choice = state.picked(in: status, locale: locale) { finish(choice.code) }
                }
                .keyboardShortcut(.defaultAction)
                .disabled(picked == nil)
            }
        }
        .padding(20)
        .frame(width: 460, height: 480)
        .onAppear { searching = true }
    }

    private func row(_ choice: SpeechLanguageChoice) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 8) {
            Image(systemName: "checkmark")
                .opacity(choice.isCurrent ? 1 : 0)
                .accessibilityLabel(L10nKey.speechPickerCurrent.text)
                .accessibilityHidden(!choice.isCurrent)
            VStack(alignment: .leading, spacing: 1) {
                Text(choice.localName)
                if choice.nativeName.localizedCaseInsensitiveCompare(choice.localName) != .orderedSame {
                    Text(choice.nativeName).font(.caption).foregroundStyle(.secondary)
                }
            }
            Spacer(minLength: 12)
            if choice.downloadBytes > 0 {
                Text(L10nKey.speechPickerSize.text(SpeechLanguageText.size(choice.downloadBytes, locale: locale)))
                    .font(.callout).foregroundStyle(.secondary)
            }
        }
        .accessibilityElement(children: .combine)
    }
}

/// Scrolls the sheet's list to the marked line when the mark moves, on opening too. Through the table view itself:
/// SwiftUI's `ScrollViewReader.scrollTo` does nothing in this list.
private struct KeepsRowInView: NSViewRepresentable {
    let code: String?
    let row: Int?

    final class Coordinator {
        /// The mark the list has been scrolled to, and the one it should show now.
        var shown: String?
        var wanted: String?
    }

    func makeCoordinator() -> Coordinator { Coordinator() }

    func makeNSView(context: Context) -> NSView { NSView() }

    func updateNSView(_ view: NSView, context: Context) {
        let coordinator = context.coordinator
        coordinator.wanted = code
        // A mark with no line, as under an empty search, is scrolled to afresh when it returns.
        guard let code, let row else { coordinator.shown = nil; return }
        // Only a moved mark scrolls: a progress update must not pull the list back from where the person scrolled it.
        guard code != coordinator.shown else { return }
        Self.scroll(from: view, coordinator, to: code, row: row, attempts: 100)
    }

    /// The table gets its window, rows and size a few turns after the sheet appears: up to about two seconds.
    private static func scroll(from view: NSView, _ coordinator: Coordinator, to code: String, row: Int, attempts: Int) {
        DispatchQueue.main.asyncAfter(deadline: .now() + 0.02) { [weak view] in
            guard let view, coordinator.wanted == code, coordinator.shown != code else { return }
            if let table = view.window?.contentView.flatMap(table), row < table.numberOfRows, table.visibleRect.height > 0 {
                table.scrollRowToVisible(row)
                coordinator.shown = code
            } else if attempts > 1 {
                scroll(from: view, coordinator, to: code, row: row, attempts: attempts - 1)
            }
        }
    }

    private static func table(in view: NSView) -> NSTableView? {
        view as? NSTableView ?? view.subviews.lazy.compactMap(table).first
    }
}
