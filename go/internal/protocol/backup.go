package protocol

type BackupDestination struct {
	Path        string
	Light, Full int
}

func (d BackupDestination) Valid() bool {
	return len(d.Path) > 0 && len(d.Path) <= 4096 && d.Light > 0 && d.Full > 0
}

type BackupRequest struct {
	Destination  BackupDestination
	Kind, Result string
}
