package model

import "time"

// XiaoshuTicket is the desktop-facing ticket record. Business actions remain
// client-side preparations; this row only stores the ticket envelope so list
// and detail views survive a restart.
type XiaoshuTicket struct {
	Id        int    `json:"id"`
	CompanyId int    `json:"company_id" gorm:"index"`
	TicketNo  string `json:"ticket_no" gorm:"type:varchar(64);uniqueIndex"`
	Status    string `json:"status" gorm:"type:varchar(32);index"`
	Title     string `json:"title" gorm:"type:varchar(255)"`
	Payload   string `json:"payload" gorm:"type:text"`
	CreatedAt int64  `json:"created_at"`
	UpdatedAt int64  `json:"updated_at"`
}

func CreateXiaoshuTicket(companyId int, ticketNo, title, payload string) (*XiaoshuTicket, error) {
	now := time.Now().Unix()
	ticket := &XiaoshuTicket{CompanyId: companyId, TicketNo: ticketNo, Status: "PENDING",
		Title: title, Payload: payload, CreatedAt: now, UpdatedAt: now}
	return ticket, DB.Create(ticket).Error
}

func ListXiaoshuTickets(companyId, page, pageSize int) ([]XiaoshuTicket, int64, error) {
	var total int64
	if err := DB.Model(&XiaoshuTicket{}).Where("company_id = ?", companyId).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	if page < 1 {
		page = 1
	}
	if pageSize <= 0 || pageSize > 100 {
		pageSize = 20
	}
	var tickets []XiaoshuTicket
	err := DB.Where("company_id = ?", companyId).Order("id DESC").
		Limit(pageSize).Offset((page - 1) * pageSize).Find(&tickets).Error
	return tickets, total, err
}
