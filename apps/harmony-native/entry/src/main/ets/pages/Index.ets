import { AppTokens } from '../theme/Tokens.ets'

enum AppRoute {
  LOGIN = 'Login',
  LOBBY = 'Lobby',
  WALLET = 'Wallet',
  RECORDS = 'Records',
  GAME_DETAIL = 'GameDetail',
}

interface BottomTabItem {
  route: AppRoute
  label: string
  accessibility: string
}

const BOTTOM_TABS: BottomTabItem[] = [
  { route: AppRoute.LOBBY, label: '大厅', accessibility: '切换到大厅' },
  { route: AppRoute.WALLET, label: '钱包', accessibility: '切换到钱包' },
  { route: AppRoute.RECORDS, label: '记录', accessibility: '切换到记录' },
]

@Component
struct PageHeading {
  title: string
  subtitle: string

  build() {
    Column({ space: 6 }) {
      Text(this.title)
        .fontSize(30)
        .fontWeight(FontWeight.Bold)
        .fontColor(AppTokens.textPrimary)
        .maxLines(2)
        .textOverflow({ overflow: TextOverflow.Ellipsis })
        .accessibilityLevel('yes')
      Text(this.subtitle)
        .fontSize(15)
        .fontColor(AppTokens.textSecondary)
        .lineHeight(22)
        .accessibilityLevel('yes')
    }
    .width('100%')
    .alignItems(HorizontalAlign.Start)
  }
}

@Component
struct InfoCard {
  title: string
  message: string

  build() {
    Column({ space: 8 }) {
      Text(this.title)
        .fontSize(18)
        .fontWeight(FontWeight.Medium)
        .fontColor(AppTokens.textPrimary)
      Text(this.message)
        .fontSize(14)
        .fontColor(AppTokens.textSecondary)
        .lineHeight(21)
    }
    .width('100%')
    .padding(18)
    .backgroundColor(AppTokens.surface)
    .borderRadius(AppTokens.radius)
    .border({ width: 1, color: AppTokens.border })
    .alignItems(HorizontalAlign.Start)
  }
}

@Component
struct PrimaryButton {
  label: string
  accessibility: string
  onPress: () => void

  build() {
    Button(this.label)
      .onClick(() => this.onPress())
      .fontSize(17)
      .fontWeight(FontWeight.SemiBold)
      .fontColor(AppTokens.accentText)
      .backgroundColor(AppTokens.accent)
      .height(AppTokens.touchTarget)
      .width('100%')
      .borderRadius(14)
      .focusable(true)
      .accessibilityText(this.accessibility)
  }
}

@Component
struct SecondaryButton {
  label: string
  accessibility: string
  onPress: () => void

  build() {
    Button(this.label)
      .onClick(() => this.onPress())
      .fontSize(15)
      .fontColor(AppTokens.textPrimary)
      .backgroundColor(AppTokens.surfaceRaised)
      .height(AppTokens.touchTarget)
      .borderRadius(14)
      .border({ width: 1, color: AppTokens.border })
      .focusable(true)
      .accessibilityText(this.accessibility)
  }
}

@Component
struct BottomTabs {
  active: AppRoute
  onSelect: (route: AppRoute) => void

  build() {
    Row({ space: 10 }) {
      ForEach(BOTTOM_TABS, (item: BottomTabItem) => {
        Button(item.label)
          .onClick(() => this.onSelect(item.route))
          .fontSize(15)
          .fontWeight(item.route === this.active ? FontWeight.Bold : FontWeight.Normal)
          .fontColor(item.route === this.active ? AppTokens.accentText : AppTokens.textSecondary)
          .backgroundColor(item.route === this.active ? AppTokens.accent : AppTokens.surface)
          .layoutWeight(1)
          .height(AppTokens.touchTarget)
          .borderRadius(14)
          .focusable(true)
          .accessibilityText(item.accessibility)
      })
    }
    .width('100%')
    .padding({ top: 10, bottom: 10 })
    .backgroundColor(AppTokens.background)
  }
}

@Entry
struct Index {
  @State pageStack: NavPathStack = new NavPathStack()
  private pageMap: PageMap = new PageMap()

  aboutToAppear(): void {
    this.pageMap.setPathByName(AppRoute.LOBBY, () => {
      this.LobbyDestination()
    })
    this.pageMap.setPathByName(AppRoute.WALLET, () => {
      this.WalletDestination()
    })
    this.pageMap.setPathByName(AppRoute.RECORDS, () => {
      this.RecordsDestination()
    })
    this.pageMap.setPathByName(AppRoute.GAME_DETAIL, () => {
      this.GameDetailDestination()
    })
  }

  build() {
    SafeArea {
      Navigation(this.pageStack) {
        this.LoginPage(() => {
          this.pageStack.replacePathByName(AppRoute.LOBBY)
        })
      }
      .navDestination(this.pageMap)
      .hideNavBar(true)
      .mode(NavigationMode.Stack)
      .width('100%')
      .height('100%')
      .backgroundColor(AppTokens.background)
    }
    .expandSafeArea([SafeAreaType.SYSTEM, SafeAreaType.CUTOUT])
    .width('100%')
    .height('100%')
    .backgroundColor(AppTokens.background)
  }

  @Builder
  LoginPage(onContinue: () => void) {
    Column() {
      Scroll() {
        Column({ space: AppTokens.spacingLarge }) {
          Text('BCGAME')
            .fontSize(16)
            .fontWeight(FontWeight.Bold)
            .fontColor(AppTokens.accent)
            .letterSpacing(4)
            .width('100%')
            .alignItems(HorizontalAlign.Start)
          Blank()
          PageHeading({
            title: '原生娱乐，从这里开始',
            subtitle: 'HarmonyOS ArkUI MVP 导航窗口。登录页仅用于原生流程占位，不采集或发送凭据。',
          })
          InfoCard({
            title: '安全基础已就位',
            message: '整数金额、服务端单调时钟、统一错误包络与稳定幂等键均由原生核心提供。',
          })
          PrimaryButton({
            label: '进入大厅',
            accessibility: '进入大厅导航占位页',
            onPress: onContinue,
          })
        }
        .width('100%')
        .padding(24)
      }
      .layoutWeight(1)
      .scrollBar(BarState.Auto)
      .width('100%')
    }
    .width('100%')
    .height('100%')
    .backgroundColor(AppTokens.background)
    .padding(24)
  }

  @Builder
  LobbyPage() {
    Column() {
      PageHeading({
        title: '大厅',
        subtitle: '原生导航占位页 · 游戏列表将在后续窗口接入共享 API',
      })
      Scroll() {
        Column({ space: 16 }) {
          InfoCard({
            title: '精选游戏',
            message: '查看游戏详情导航与可访问控件。此处不会加载真实游戏或发起投注。',
          })
          PrimaryButton({
            label: '打开游戏详情',
            accessibility: '打开游戏详情占位页',
            onPress: () => this.pageStack.pushPathByName(AppRoute.GAME_DETAIL),
          })
          Row({ space: 12 }) {
            SecondaryButton({
              label: '钱包',
              accessibility: '打开钱包占位页',
              onPress: () => this.pageStack.replacePathByName(AppRoute.WALLET),
            })
            .layoutWeight(1)
            SecondaryButton({
              label: '记录',
              accessibility: '打开记录占位页',
              onPress: () => this.pageStack.replacePathByName(AppRoute.RECORDS),
            })
            .layoutWeight(1)
          }
        }
        .width('100%')
        .padding({ top: 20 })
      }
      .layoutWeight(1)
      .scrollBar(BarState.Auto)
      .width('100%')
      BottomTabs({
        active: AppRoute.LOBBY,
        onSelect: (route: AppRoute) => this.selectTab(route),
      })
    }
    .width('100%')
    .height('100%')
    .backgroundColor(AppTokens.background)
    .padding({ left: 24, right: 24, top: 16 })
  }

  @Builder
  WalletPage() {
    Column() {
      PageHeading({
        title: '钱包',
        subtitle: '余额与流水占位 · 金额仅以安全整数最小单位接入',
      })
      Scroll() {
        Column({ space: 16 }) {
          InfoCard({
            title: '尚未连接钱包',
            message: '后续将读取 /wallets 与钱包流水；本窗口不展示虚构余额，也不处理真实支付。',
          })
          SecondaryButton({
            label: '返回大厅',
            accessibility: '从钱包返回大厅',
            onPress: () => this.pageStack.replacePathByName(AppRoute.LOBBY),
          })
        }
        .width('100%')
        .padding({ top: 20 })
      }
      .layoutWeight(1)
      .scrollBar(BarState.Auto)
      .width('100%')
      BottomTabs({
        active: AppRoute.WALLET,
        onSelect: (route: AppRoute) => this.selectTab(route),
      })
    }
    .width('100%')
    .height('100%')
    .backgroundColor(AppTokens.background)
    .padding({ left: 24, right: 24, top: 16 })
  }

  @Builder
  RecordsPage() {
    Column() {
      PageHeading({
        title: '记录',
        subtitle: '注单与账变记录占位 · 时间戳以服务端时间为准',
      })
      Scroll() {
        Column({ space: 16 }) {
          InfoCard({
            title: '暂无已连接数据',
            message: '后续使用游标分页读取注单与流水，并用单调时钟投影服务端倒计时。',
          })
          SecondaryButton({
            label: '返回大厅',
            accessibility: '从记录返回大厅',
            onPress: () => this.pageStack.replacePathByName(AppRoute.LOBBY),
          })
        }
        .width('100%')
        .padding({ top: 20 })
      }
      .layoutWeight(1)
      .scrollBar(BarState.Auto)
      .width('100%')
      BottomTabs({
        active: AppRoute.RECORDS,
        onSelect: (route: AppRoute) => this.selectTab(route),
      })
    }
    .width('100%')
    .height('100%')
    .backgroundColor(AppTokens.background)
    .padding({ left: 24, right: 24, top: 16 })
  }

  @Builder
  GameDetailPage() {
    Column() {
      PageHeading({
        title: '游戏详情',
        subtitle: '核心导航占位页 · 不包含游戏引擎、Web 容器或真实投注操作',
      })
      Scroll() {
        Column({ space: 16 }) {
          InfoCard({
            title: '后续窗口接入',
            message: '桌台状态、封盘倒计时和注单提交将使用服务端时间与稳定幂等键。',
          })
          SecondaryButton({
            label: '返回大厅',
            accessibility: '从游戏详情返回大厅',
            onPress: () => this.goBack(),
          })
        }
        .width('100%')
        .padding({ top: 20 })
      }
      .layoutWeight(1)
      .scrollBar(BarState.Auto)
      .width('100%')
    }
    .width('100%')
    .height('100%')
    .backgroundColor(AppTokens.background)
    .padding({ left: 24, right: 24, top: 16 })
  }

  @Builder
  LobbyDestination() {
    this.LobbyPage()
  }

  @Builder
  WalletDestination() {
    this.WalletPage()
  }

  @Builder
  RecordsDestination() {
    this.RecordsPage()
  }

  @Builder
  GameDetailDestination() {
    this.GameDetailPage()
  }

  private selectTab(route: AppRoute): void {
    if (route === AppRoute.LOBBY || route === AppRoute.WALLET || route === AppRoute.RECORDS) {
      this.pageStack.replacePathByName(route)
    }
  }

  private goBack(): void {
    if (this.pageStack.getStackSize() > 1) {
      this.pageStack.pop()
    } else {
      this.pageStack.replacePathByName(AppRoute.LOBBY)
    }
  }
}
