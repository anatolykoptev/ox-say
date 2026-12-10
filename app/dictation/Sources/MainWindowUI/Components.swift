import DictationCore
import SwiftUI

/// "Everything stays on this Mac. Nothing is sent anywhere." with a lock — the honest variant when
/// the notes folder itself is uploaded to iCloud by macOS (#532).
struct PrivacyLine: View {
    var notesFolderSyncs = false

    var body: some View {
        Label(notesFolderSyncs ? L10nKey.privacyLineICloud.text : L10nKey.privacyLine.text, systemImage: "lock.fill")
            .font(.footnote)
            .foregroundStyle(.secondary)
            .labelStyle(.titleAndIcon)
    }
}

/// The status of a meeting: a spinner while work runs, else a coloured dot, and the plain words.
struct StatusLabel: View {
    let status: MeetingStatusLine

    var body: some View {
        HStack(spacing: 5) {
            if status.isBusy {
                if status == .recording {
                    Circle().fill(.red).frame(width: 8, height: 8)
                } else {
                    ProgressView().controlSize(.mini).scaleEffect(0.8).frame(width: 10, height: 10)
                }
            } else {
                Circle().fill(color).frame(width: 8, height: 8)
            }
            Text(status.titleKey.text)
        }
        .font(.caption)
        .foregroundStyle(.secondary)
    }

    private var color: Color {
        switch status {
        case .ready: return .green
        case .transcriptOnly: return .orange
        case .failed: return .red
        default: return .secondary
        }
    }
}

/// A round badge with the speaker's initials, in a colour that stays with the speaker.
struct SpeakerAvatar: View {
    let name: String
    let index: Int
    var size: CGFloat = 28

    static let palette: [Color] = [.blue, .orange, .purple, .teal, .pink, .indigo, .green]

    static func color(_ index: Int) -> Color { palette[abs(index) % palette.count] }

    var body: some View {
        Text(initials)
            .font(.system(size: size * 0.42, weight: .semibold))
            .foregroundStyle(.white)
            .frame(width: size, height: size)
            .background(Self.color(index).gradient, in: Circle())
            .accessibilityHidden(true)
    }

    private var initials: String {
        let letters = name.split(separator: " ").prefix(2).compactMap { $0.first.map(String.init) }
        let s = letters.joined().uppercased()
        return s.isEmpty ? "?" : s
    }
}

/// A key as a small cap: "⌃Space".
struct KeyCap: View {
    let title: String

    var body: some View {
        Text(title)
            .font(.system(.title3, design: .rounded).weight(.medium))
            .padding(.horizontal, 12)
            .padding(.vertical, 5)
            .background(.background, in: RoundedRectangle(cornerRadius: 8))
            .overlay(RoundedRectangle(cornerRadius: 8).strokeBorder(.quaternary, lineWidth: 1))
            .shadow(color: .black.opacity(0.12), radius: 0, y: 1.5)
    }
}

/// A Form row that says what it is on the left and what it holds on the right, with a hint line under the title.
struct HintedRow<Trailing: View>: View {
    let title: String
    var hint: String?
    @ViewBuilder var trailing: () -> Trailing

    var body: some View {
        HStack(alignment: .center, spacing: 12) {
            VStack(alignment: .leading, spacing: 2) {
                Text(title)
                if let hint {
                    Text(hint).font(.caption).foregroundStyle(.secondary)
                }
            }
            Spacer(minLength: 12)
            trailing()
        }
    }
}

/// A one-line message across the top of a page, with a close button, or (with `actionTitle`) a button of its own.
struct NoticeBar: View {
    let text: String
    var symbol = "info.circle.fill"
    var tint: Color = .accentColor
    var actionTitle: String?
    let action: () -> Void

    var body: some View {
        HStack(spacing: 10) {
            Image(systemName: symbol).foregroundStyle(tint)
            Text(text).lineLimit(3).frame(maxWidth: .infinity, alignment: .leading)
            if let actionTitle {
                Button(actionTitle, action: action).controlSize(.small)
            } else {
                IconButton(symbol: "xmark", labelKey: .a11yDismiss, action: action)
            }
        }
        .font(.callout)
        .padding(.horizontal, 14).padding(.vertical, 8)
        .background(tint.opacity(0.12))
    }
}

extension View {
    /// A section footer as the grouped form draws the others: leading, callout size, secondary colour. Explicit for a
    /// footer under rows whose trailing content (a status line) otherwise pulls it to the right at body size.
    func sectionFooterStyle() -> some View {
        font(.callout)
            .foregroundStyle(.secondary)
            .multilineTextAlignment(.leading)
            .frame(maxWidth: .infinity, alignment: .leading)
    }
}
