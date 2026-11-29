import Runner from '@ohos.app.ability.testRunner'
import Hypium from '@ohos.hypium/Hypium'

export default class OpenHarmonyTestRunner extends Runner {
  constructor() {
    super('HapTestRunner')
  }

  onPrepare(): void {
    Hypium.hypiumTest()
  }
}
