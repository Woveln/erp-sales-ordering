package sales

const detailPhasePostWrite = "detail_post_write"

type detailPlanRow struct {
	LineIndex           int
	RowID               int64
	Business            string
	Signature           string
	Before              map[string]string
	Fields              map[string]string
	InitialSendFields   map[string]string
	InitialSendBusiness string
	Presence            map[string]string
	SendSequence        int64
	State               string
	Readback            map[string]string
	Warning             string
}
