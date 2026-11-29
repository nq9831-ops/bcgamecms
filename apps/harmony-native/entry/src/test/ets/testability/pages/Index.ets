@Entry
@Component
struct Index {
  build() {
    Column() {
      Text('Running native contract tests')
        .fontSize(18)
        .fontColor('#F4F7FB')
        .padding(24)
    }
    .width('100%')
    .height('100%')
    .backgroundColor('#090E17')
    .justifyContent(FlexAlign.Center)
  }
}
