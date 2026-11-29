import SwiftUI

struct AppRoot: View {
    @State private var isAuthenticated = false

    var body: some View {
        RootBackground {
            Group {
                if isAuthenticated {
                    MainTabs()
                } else {
                    LoginPlaceholder(onContinue: { isAuthenticated = true })
                }
            }
        }
        .tint(Theme.accent)
    }
}

private struct RootBackground<Content: View>: View {
    @ViewBuilder var content: Content

    var body: some View {
        ZStack {
            Theme.background.ignoresSafeArea()
            content
        }
    }
}

private struct LoginPlaceholder: View {
    let onContinue: () -> Void

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 28) {
                VStack(alignment: .leading, spacing: 12) {
                    Label("BCGAME · iOS", systemImage: "app.fill")
                        .font(.headline)
                        .foregroundStyle(Theme.accent)
                    Text("原生游戏大厅")
                        .font(.largeTitle.bold())
                    Text("SwiftUI 原生 MVP 导航占位页。此操作不会提交账号或创建真实会话。")
                        .font(.body)
                        .foregroundStyle(Theme.secondaryText)
                }
                .accessibilityElement(children: .combine)

                NativeCard {
                    VStack(alignment: .leading, spacing: 12) {
                        Label("安全入口", systemImage: "lock.shield")
                            .font(.title3.bold())
                        Text("正式版本将在这里接入共享登录契约、令牌安全存储和会话恢复。")
                            .foregroundStyle(Theme.secondaryText)
                    }
                }

                Button(action: onContinue) {
                    Label("进入大厅（MVP 占位）", systemImage: "arrow.right")
                }
                .buttonStyle(PrimaryButtonStyle())
                .accessibilityHint("仅打开原生大厅占位页，不执行真实登录")
            }
            .padding(Theme.spacing)
            .frame(maxWidth: 640)
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .center)
        }
        .scrollBounceBehavior(.basedOnSize)
    }
}

private struct MainTabs: View {
    var body: some View {
        TabView {
            NavigationStack {
                LobbyPlaceholder()
            }
            .tabItem {
                Label("大厅", systemImage: "square.grid.2x2.fill")
            }

            NavigationStack {
                PlaceholderPage(
                    title: "钱包",
                    systemImage: "wallet.pass",
                    message: "余额、充提现和支付通道将使用整数最小单位，并通过稳定幂等键提交。"
                )
            }
            .tabItem {
                Label("钱包", systemImage: "wallet.pass")
            }

            NavigationStack {
                PlaceholderPage(
                    title: "记录",
                    systemImage: "list.bullet.rectangle",
                    message: "注单与账本记录将按共享游标分页契约展示。"
                )
            }
            .tabItem {
                Label("记录", systemImage: "list.bullet.rectangle")
            }
        }
    }
}

private struct LobbyPlaceholder: View {
    @State private var selectedGame: GameDetailRoute?
    private let games = [
        GameSummary(id: "sicbo", title: "骰宝", subtitle: "三颗骰子 · 玩法占位", systemImage: "die.face.5"),
        GameSummary(id: "baccarat", title: "百家乐", subtitle: "经典桌台 · 玩法占位", systemImage: "suit.club")
    ]

    var body: some View {
        ScrollView {
            LazyVStack(spacing: 14) {
                Text("欢迎回来")
                    .font(.largeTitle.bold())
                    .frame(maxWidth: .infinity, alignment: .leading)

                Text("选择一个游戏查看原生详情占位页。")
                    .foregroundStyle(Theme.secondaryText)
                    .frame(maxWidth: .infinity, alignment: .leading)

                ForEach(games) { game in
                    Button {
                        selectedGame = GameDetailRoute(id: game.id, title: game.title)
                    } label: {
                        NativeCard {
                            HStack(spacing: 16) {
                                Image(systemName: game.systemImage)
                                    .font(.title2)
                                    .foregroundStyle(Theme.accent)
                                    .frame(width: 44, height: 44)
                                    .accessibilityHidden(true)
                                VStack(alignment: .leading, spacing: 4) {
                                    Text(game.title)
                                        .font(.headline)
                                    Text(game.subtitle)
                                        .font(.subheadline)
                                        .foregroundStyle(Theme.secondaryText)
                                }
                                Spacer(minLength: 12)
                                Image(systemName: "chevron.right")
                                    .foregroundStyle(Theme.secondaryText)
                                    .accessibilityHidden(true)
                            }
                        }
                    }
                    .buttonStyle(.plain)
                    .accessibilityLabel(game.title)
                    .accessibilityHint("打开\(game.title)详情占位页")
                }
            }
            .padding(Theme.spacing)
            .frame(maxWidth: 720)
            .frame(maxWidth: .infinity)
        }
        .background(Theme.background)
        .navigationTitle("大厅")
#if os(iOS)
        .navigationBarTitleDisplayMode(.inline)
#endif
        .navigationDestination(item: $selectedGame) { route in
            GameDetailPlaceholder(route: route)
        }
    }
}

private struct PlaceholderPage: View {
    let title: String
    let systemImage: String
    let message: String

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: Theme.spacing) {
                NativeCard {
                    VStack(alignment: .leading, spacing: 16) {
                        Image(systemName: systemImage)
                            .font(.largeTitle)
                            .foregroundStyle(Theme.accent)
                            .accessibilityHidden(true)
                        Text(title)
                            .font(.title2.bold())
                        Text(message)
                            .foregroundStyle(Theme.secondaryText)
                        Text("MVP 占位 · 尚未连接真实数据")
                            .font(.caption)
                            .foregroundStyle(Theme.secondaryText)
                    }
                }
            }
            .padding(Theme.spacing)
            .frame(maxWidth: 720)
            .frame(maxWidth: .infinity)
        }
        .background(Theme.background)
        .navigationTitle(title)
#if os(iOS)
        .navigationBarTitleDisplayMode(.inline)
#endif
    }
}

private struct GameDetailPlaceholder: View {
    let route: GameDetailRoute

    var body: some View {
        PlaceholderPage(
            title: route.title,
            systemImage: "gamecontroller",
            message: "游戏 ID：\(route.id)。桌台状态、封盘倒计时和投注操作将在后续窗口接入共享契约。"
        )
    }
}

private struct GameSummary: Identifiable {
    let id: String
    let title: String
    let subtitle: String
    let systemImage: String
}

private struct GameDetailRoute: Hashable {
    let id: String
    let title: String
}
