import { AbilityConstant, UIAbility, Want } from '@kit.AbilityKit'
import { WindowStage } from '@kit.ArkUI'

export default class EntryAbility extends UIAbility {
  onCreate(want: Want, launchParam: AbilityConstant.LaunchParam): void {}

  onWindowStageCreate(windowStage: WindowStage): void {
    windowStage.loadContent('pages/Index', (error: BusinessError) => {
      if (error.code !== 0) {
        throw new Error('Unable to load the native ArkUI shell')
      }
    })
  }

  onWindowStageDestroy(): void {}

  onDestroy(): void {}
}
