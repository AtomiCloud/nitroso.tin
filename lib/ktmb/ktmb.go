package ktmb

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"

	"github.com/rs/zerolog"
)

type Ktmb struct {
	ApiUrl    string
	AppUrl    string
	Signature string
	logger    *zerolog.Logger
	client    *http.Client
}

func New(apiUrl, appUrl string, ktmbSignature string, logger *zerolog.Logger, proxy *string, warm WarmConfig) Ktmb {

	var p *string
	if proxy != nil {
		p = proxy
		if *p == "" {
			p = nil
		}
	} else {
		p = nil
	}

	// DNS cache + warmer only when a warm pool is requested (e.g. the reserver);
	// otherwise behave as a plain pooled client.
	var dc *dnsCache
	if warm.PoolSize > 0 {
		dc = newDNSCache(logger)
	}
	client := newHTTPClient(p, dc, warm.PoolSize)
	if warm.FastTls {
		fast := &fastTLS{dial: (&net.Dialer{}).DialContext, logger: logger}
		if dc != nil {
			fast.dial = dc.dialContext
		}
		client.Transport.(*http.Transport).DialTLSContext = fast.dialTLS // not used for calls through a proxy
	}
	if warm.PoolSize > 0 {
		startWarmPool(context.Background(), client, dc, apiUrl, appUrl, warm, logger)
	}

	return Ktmb{
		ApiUrl:    apiUrl,
		AppUrl:    appUrl,
		Signature: ktmbSignature,
		logger:    logger,
		client:    client,
	}
}

var apiHost = map[string]string{
	"Host": "shuttleonline-api.ktmb.com.my",
}

var appHost = map[string]string{
	"Host": "online-api.ktmb.com.my",
}

func (k *Ktmb) NewApi() HttpConfig {
	return HttpConfig{
		Url: k.ApiUrl,
		Header: map[string]string{
			"Content-Type":     "application/json",
			"requestSignature": k.Signature,
		},
		logger: k.logger,
		client: k.client,
	}
}

func (k *Ktmb) NewApp() HttpConfig {
	return HttpConfig{
		Url: k.AppUrl,
		Header: map[string]string{
			"Content-Type":     "application/json",
			"requestSignature": k.Signature,
		},
		logger: k.logger,
		client: k.client,
	}
}

func (k *Ktmb) Login(email string, password string) (GenericRes[LoginRes], error) {
	client := NewHttp[LoginReq, GenericRes[LoginRes]](k.NewApi())
	req := LoginReq{
		Email:    email,
		Password: password,
	}
	r, err := client.SendWith("POST", "v1/account/EmailLogin", req)
	if err != nil {
		k.logger.Error().Err(err).Msg("Failed to login")
		return GenericRes[LoginRes]{}, err
	}
	return r, nil
}

// Logout releases the KTMB session tied to userData.
// POST online-api.ktmb.com.my/v1/account/Logout → {"status":true,"messages":[]}.
// Always call after a manual poll/booking flow to free the single-session lock
// (KTMB allows only one active session per account).
func (k *Ktmb) Logout(userData string) (GenericRes[*interface{}], error) {
	// KTMB can repeat what it does not like: the http client must not log this answer
	api, quiet := k.NewApi(), zerolog.Nop()
	api.logger = &quiet
	client := NewHttp[map[string]string, GenericRes[*interface{}]](api)
	hide := func(text string) string { return strings.ReplaceAll(text, userData, "<token>") }
	var r GenericRes[*interface{}]
	// KTMB refuses an empty body ("A non-empty request body is required.", 2026-12-23). Whether it
	// wants anything in it is not known, so the token goes into the body only if {} is refused.
	for _, body := range []map[string]string{{}, {"userData": userData}} {
		var err error
		r, err = client.SendWith("POST", "v1/account/Logout", body, map[string]string{"userData": userData})
		var status *HttpStatusError
		badRequest := errors.As(err, &status) && status.StatusCode == http.StatusBadRequest
		if err != nil {
			err = errors.New(hide(err.Error()))
			k.logger.Error().Err(err).Int("bodyFields", len(body)).Msg("Failed to logout")
			if badRequest && len(body) == 0 {
				continue
			}
			return GenericRes[*interface{}]{}, err
		}
		if r.Status {
			break
		}
		for i := range r.Messages {
			r.Messages[i] = hide(r.Messages[i])
		}
		k.logger.Warn().Strs("messages", r.Messages).Int("bodyFields", len(body)).Msg("KTMB refused the logout")
	}
	return r, nil
}

func (k *Ktmb) StationsAll(userData string) (GenericRes[StationsAllRes], error) {
	return k.StationsAllContext(context.Background(), userData)
}

func (k *Ktmb) StationsAllContext(ctx context.Context, userData string) (GenericRes[StationsAllRes], error) {
	client := NewHttp[string, GenericRes[StationsAllRes]](k.NewApp())
	r, err := client.SendContext(ctx, "POST", "/v1/shuttletrip/Station", apiHost, map[string]string{
		"userData": userData,
	})
	if err != nil {
		k.logger.Error().Err(err).Msg("Failed to get all stations")
		return GenericRes[StationsAllRes]{}, err
	}
	return r, nil
}

func (k *Ktmb) SearchStations(userData, fromStationId, fromStationData, toStationId, toStationData, onwardDate string, passengerCount int64) (GenericRes[SearchStationsRes], error) {
	return k.SearchStationsContext(context.Background(), userData, fromStationId, fromStationData, toStationId, toStationData, onwardDate, passengerCount)
}

func (k *Ktmb) SearchStationsContext(ctx context.Context, userData, fromStationId, fromStationData, toStationId, toStationData, onwardDate string, passengerCount int64) (GenericRes[SearchStationsRes], error) {
	client := NewHttp[SearchReq, GenericRes[SearchStationsRes]](k.NewApp())
	req := SearchReq{
		FromStationData: fromStationData,
		FromStationID:   fromStationId,
		OnwardDate:      onwardDate,
		PassengerCount:  passengerCount,
		ToStationData:   toStationData,
		ToStationID:     toStationId,
	}
	r, err := client.SendWithContext(ctx, "POST", "/v1/shuttletrip/Search", req, apiHost, map[string]string{
		"userData": userData,
	})
	if err != nil {
		k.logger.Error().Err(err).Msg("Failed to get search stations")
		return GenericRes[SearchStationsRes]{}, err
	}
	return r, nil
}

func (k *Ktmb) Trip(userData, departDate, searchData string) (GenericRes[TripAllRes], error) {
	return k.TripContext(context.Background(), userData, departDate, searchData)
}

func (k *Ktmb) TripContext(ctx context.Context, userData, departDate, searchData string) (GenericRes[TripAllRes], error) {
	client := NewHttp[TripReq, GenericRes[TripAllRes]](k.NewApp())
	req := TripReq{
		BookingTripSequenceNo: 1,
		DepartDate:            departDate,
		SearchData:            searchData,
	}
	r, err := client.SendWithContext(ctx, "POST", "/v1/shuttletrip/Trip", req, apiHost, map[string]string{
		"userData": userData,
	})
	if err != nil {
		k.logger.Error().Err(err).Msg("Failed to fetch trips")
		return GenericRes[TripAllRes]{}, err
	}
	return r, nil
}

func (k *Ktmb) Reserve(userData, appInformation, searchData, tripData string) (GenericRes[ReserveRes], error) {
	return k.ReserveContext(context.Background(), userData, appInformation, searchData, tripData)
}

func (k *Ktmb) ReserveContext(ctx context.Context, userData, appInformation, searchData, tripData string) (GenericRes[ReserveRes], error) {
	client := NewHttp[ReserveReq, GenericRes[ReserveRes]](k.NewApp())
	req := ReserveReq{
		AppInformation: appInformation,
		SearchData:     searchData,
		Trips: []Trip{
			{
				TripData: tripData,
			},
		},
	}
	r, err := client.SendWithContext(ctx, "POST", "/v1/shuttletrip/Reserve", req, apiHost, map[string]string{
		"userData": userData,
	})
	if err != nil {
		k.logger.Error().Err(err).Msg("Failed to reserve")
		return GenericRes[ReserveRes]{}, err
	}
	return r, nil
}

func (k *Ktmb) BookStart(userData, bookingData string) (GenericRes[BookStartRes], error) {
	client := NewHttp[BookStartReq, GenericRes[BookStartRes]](k.NewApp())

	req := BookStartReq{
		BookingData: bookingData,
	}

	r, err := client.SendWith("POST", "/v1/bookshuttle/GetBookingForUpdate", req, apiHost, map[string]string{
		"userData": userData,
	})
	if err != nil {
		k.logger.Error().Err(err).Msg("Failed to book start")
		return GenericRes[BookStartRes]{}, err
	}
	return r, nil
}

func (k *Ktmb) SetPassenger(userData, bookingData string, passengers []PassengerReq) (GenericRes[SetPassengerRes], error) {
	client := NewHttp[SetPassengerReq, GenericRes[SetPassengerRes]](k.NewApp())

	req := SetPassengerReq{
		BookingData: bookingData,
		Passengers:  passengers,
	}

	r, err := client.SendWith("POST", "/v1/bookshuttle/UpdatePassenger", req, apiHost, map[string]string{
		"userData": userData,
	})
	if err != nil {
		k.logger.Error().Err(err).Msg("Failed to set passenger")
		return GenericRes[SetPassengerRes]{}, err
	}
	return r, nil
}

func (k *Ktmb) Pay(userData, bookingData, method string, amount float32) (GenericRes[PaymentRes], error) {
	client := NewHttp[PayReq, GenericRes[PaymentRes]](k.NewApp())

	req := PayReq{
		BookingData:    bookingData,
		DiscountAmount: 0,
		EWalletAmount:  0,
		PaymentAmount:  amount,
		PaymentMethod:  method,
		TotalAmount:    amount,
	}

	r, err := client.SendWith("POST", "/v1/bookshuttle/UpdatePayment", req, apiHost, map[string]string{
		"userData": userData,
	})
	if err != nil {
		k.logger.Error().Err(err).Msg("Failed to pay")
		return GenericRes[PaymentRes]{}, err
	}
	return r, nil
}

func (k *Ktmb) Complete(userData, bookingData string) (GenericRes[CompleteRes], error) {
	client := NewHttp[CompleteReq, GenericRes[CompleteRes]](k.NewApp())

	req := CompleteReq{
		BookingData: bookingData,
	}

	r, err := client.SendWith("POST", "/v1/bookshuttle/Summary", req, apiHost, map[string]string{
		"userData": userData,
	})
	if err != nil {
		k.logger.Error().Err(err).Msg("Failed to complete")
		return GenericRes[CompleteRes]{}, err
	}
	return r, nil
}

func (k *Ktmb) PrintTicket(userData, bookingNo, ticketNo string) ([]byte, error) {
	client := NewHttp[PrintTicketReq, string](k.NewApi())

	req := PrintTicketReq{
		BookingNo: bookingNo,
		Tickets: []PrintTicketTicketReq{
			{
				TicketNo: ticketNo,
			},
		},
	}
	r, err := client.BinarySendWith("POST", "/v1/booking/PrintTicketPdf", req, appHost, map[string]string{
		"userData": userData,
	})
	if err != nil {
		k.logger.Error().Err(err).Msg("Failed to print ticket")
		return r, err
	}
	return r, nil
}

func (k *Ktmb) Cancel(userData, bookingData string) (GenericRes[*interface{}], error) {
	return k.CancelContext(context.Background(), userData, bookingData)
}

func (k *Ktmb) CancelContext(ctx context.Context, userData, bookingData string) (GenericRes[*interface{}], error) {
	client := NewHttp[CancelReserveReq, GenericRes[*interface{}]](k.NewApp())

	req := CancelReserveReq{
		BookingData: bookingData,
	}
	r, err := client.SendWithContext(ctx, "POST", "/v1/bookshuttle/Cancel", req, apiHost, map[string]string{
		"userData": userData,
	})
	if err != nil {
		k.logger.Error().Err(err).Msg("Failed to print ticket")
		return GenericRes[*interface{}]{}, err
	}
	return r, nil
}

func (k *Ktmb) GetTicket(userData, bookingNo, ticketNo string) (GenericRes[GetTicketRes], error) {
	client := NewHttp[GetTicketReq, GenericRes[GetTicketRes]](k.NewApi())

	req := GetTicketReq{
		BookingNo: bookingNo,
		Tickets: []GetTicketTicketReq{
			{
				TicketNo: ticketNo,
			},
		},
	}
	r, err := client.SendWith("POST", "v1/booking/PrintTicket", req, appHost, map[string]string{
		"userData": userData,
	})
	if err != nil {
		k.logger.Error().Err(err).Msg("Failed to print ticket")
		return GenericRes[GetTicketRes]{}, err
	}
	return r, nil
}

// GetTicketRaw preserves KTMB fields that have not yet been modeled. It is
// used by the refund backfill probe to inspect already-refunded tickets without
// silently discarding potential refund metadata during JSON decoding.
func (k *Ktmb) GetTicketRaw(userData, bookingNo, ticketNo string) (GenericRes[json.RawMessage], error) {
	client := NewHttp[GetTicketReq, GenericRes[json.RawMessage]](k.NewApi())
	req := GetTicketReq{
		BookingNo: bookingNo,
		Tickets: []GetTicketTicketReq{{
			TicketNo: ticketNo,
		}},
	}
	r, err := client.SendWith("POST", "v1/booking/PrintTicket", req, appHost, map[string]string{
		"userData": userData,
	})
	if err != nil {
		k.logger.Error().Err(err).Msg("Failed to get raw ticket response")
		return GenericRes[json.RawMessage]{}, err
	}
	return r, nil
}

func (k *Ktmb) RefundTicket(userData, password, bookingData, ticketData string) (GenericRes[*interface{}], error) {

	client := NewHttp[RefundTicketReq, GenericRes[*interface{}]](k.NewApi())

	req := RefundTicketReq{
		BookingData:    bookingData,
		RefundPassword: password,
		Tickets: []RefundTicketTicketReq{
			{
				TicketData: ticketData,
			},
		},
	}

	r, err := client.SendWith("POST", "v1/booking/RefundTicket", req, appHost, map[string]string{
		"userData": userData,
	})
	if err != nil {
		k.logger.Error().Err(err).Msg("Failed to print ticket")
		return GenericRes[*interface{}]{}, err
	}
	return r, nil
}

func (k *Ktmb) ListTicket(userData string, page int64) (GenericRes[TicketListRes], error) {
	client := NewHttp[TicketListReq, GenericRes[TicketListRes]](k.NewApi())

	req := TicketListReq{
		Page: page,
	}
	r, err := client.SendWith("POST", "v1/booking/UpcomingShuttleList", req, appHost, map[string]string{
		"userData": userData,
	})
	if err != nil {
		k.logger.Error().Err(err).Msg("Failed to list ticket")
		return GenericRes[TicketListRes]{}, err
	}
	return r, nil
}

func (k *Ktmb) GetRefundPolicy(userData, bookingData, ticketData string) (GenericRes[RefundPolicyRes], error) {
	client := NewHttp[RefundPolicyReq, GenericRes[RefundPolicyRes]](k.NewApi())

	req := RefundPolicyReq{
		BookingData: bookingData,
		Tickets:     []RefundPolicyTicketReq{{TicketData: ticketData}},
	}
	r, err := client.SendWith("POST", "v1/booking/GetRefundTicketPolicy", req, appHost, map[string]string{
		"userData": userData,
	})
	if err != nil {
		k.logger.Error().Err(err).Msg("Failed to refund ticket policy")
		return GenericRes[RefundPolicyRes]{}, err
	}
	return r, nil
}
