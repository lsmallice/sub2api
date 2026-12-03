package service

func ProvideAccountOperationsService(repo AccountOperationsRepository, settings SettingRepository, groups GroupRepository, proxies ProxyRepository, tester *AccountTestService, gateway *OpenAIGatewayService) *AccountOperationsService {
	svc := NewAccountOperationsService(repo, settings, groups, proxies)
	if tester != nil {
		tester.SetAccountOperations(svc)
		svc.admission = NewAccountOperationsAdmissionWorker(repo, tester)
		if svc.admission != nil {
			startBackgroundJob(svc.admission.Start)
		}
	}
	if gateway != nil {
		gateway.SetNativeSmartWSObserver(svc.ObserveNativeSmartWSOutcome)
	}
	// Gateways observe their own requests even when shared maintenance is hosted
	// elsewhere, so a blue/green standby never reconciles the fleet or advances
	// the evidence generation on its own. Durable leases deduplicate the rest.
	if !CryptoAdminTestMode() {
		svc.StartGateway()
	}
	startBackgroundJob(svc.StartMaintenance)
	return svc
}

func ProvideAccountProcurementService(repo AccountProcurementRepository, suppliers *AccountSupplierService, operations AccountProcurementOperations) *AccountProcurementService {
	svc := NewAccountProcurementService(repo, suppliers, operations)
	startBackgroundJob(svc.Start)
	return svc
}
