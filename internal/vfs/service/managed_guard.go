package service

import "context"

type legacyAccessChecker interface {
	CheckLegacyAccess(context.Context, bool, ...string) error
}

func (s *Service) checkLegacy(ctx context.Context, recursive bool, paths ...string) error {
	if s == nil {
		return nil
	}
	if checker, ok := s.repo.(legacyAccessChecker); ok {
		return checker.CheckLegacyAccess(ctx, recursive, paths...)
	}
	return nil // Existing test doubles and non-PostgreSQL legacy consumers.
}
