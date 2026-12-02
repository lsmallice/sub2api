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
	// elsewhere. Durable database coordination deduplicates transitions.
	if !CryptoAdminTestMode() {
		svc.StartGateway()
	}
	return svc
}

func ProvideAccountProcurementService(repo AccountProcurementRepository, suppliers *AccountSupplierService, operations AccountProcurementOperations) *AccountProcurementService {
	svc := NewAccountProcurementService(repo, suppliers, operations)
	startBackgroundJob(svc.Start)
	return svc
}
