package system_culling

import (
	"app/base/core"
	"app/base/mqueue"
	"app/base/utils"
	"app/tasks"
)

func RunSystemCulling() {
	tasks.HandleContextCancel(tasks.WaitAndExit)
	core.ConfigureApp()

	topic := utils.FailIfEmpty(utils.CoreCfg.AdvisoryUpdateTopic, "ADVISORY_UPDATE_TOPIC")
	writer := mqueue.NewKeyedKafkaWriterFromEnv(topic)
	defer pushMetrics()

	err := runSystemCulling(writer)
	if err != nil {
		utils.LogPanic("err", err, "System culling")
		return
	}
	utils.LogInfo("System culling tasks performed successfully")
}

func pushMetrics() {
	if err := Metrics().Add(); err != nil {
		utils.LogInfo("err", err, "Could not push to pushgateway")
	}
}
