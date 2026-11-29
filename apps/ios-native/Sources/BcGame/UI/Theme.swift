import SwiftUI

enum Theme {
    static let background = Color(red: 0.035, green: 0.047, blue: 0.078)
    static let surface = Color(red: 0.071, green: 0.090, blue: 0.137)
    static let surfaceRaised = Color(red: 0.098, green: 0.125, blue: 0.188)
    static let accent = Color(red: 0.36, green: 0.90, blue: 0.65)
    static let secondaryText = Color(white: 0.70)
    static let border = Color.white.opacity(0.10)

    static let spacing: CGFloat = 20
    static let cornerRadius: CGFloat = 18
    static let minimumControlSize: CGFloat = 48
}

struct PrimaryButtonStyle: ButtonStyle {
    @Environment(\.isEnabled) private var isEnabled

    func makeBody(configuration: Configuration) -> some View {
        configuration.label
            .font(.headline)
            .foregroundStyle(Color.black)
            .frame(maxWidth: .infinity, minHeight: Theme.minimumControlSize)
            .padding(.horizontal, Theme.spacing)
            .background(Theme.accent, in: RoundedRectangle(cornerRadius: 14, style: .continuous))
            .opacity(isEnabled ? 1 : 0.45)
            .scaleEffect(configuration.isPressed ? 0.98 : 1)
    }
}

struct NativeCard<Content: View>: View {
    @ViewBuilder var content: Content

    var body: some View {
        content
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(Theme.spacing)
            .background(Theme.surface, in: RoundedRectangle(cornerRadius: Theme.cornerRadius, style: .continuous))
            .overlay {
                RoundedRectangle(cornerRadius: Theme.cornerRadius, style: .continuous)
                    .strokeBorder(Theme.border, lineWidth: 1)
            }
    }
}
